package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"aiteam/internal/types"
)

// sessions 域哨兵错误：消费方用 errors.Is 映射 HTTP 语义。ErrSessionInvalid
// 唯一消费点在心跳中间件（理论不可达，中间件自兜 500）；ErrSessionNotFound
// 不经 writeStoreError 通用映射（write_store_error_test.go 清单二刻意不映射，
// 落 default 500）——chat 形态 handler 内 errors.Is 专属口→404
// target_session_not_found。
var (
	// ErrSessionInvalid 会话参数无效（name/role 空串或纯空白；role 不枚举硬校验
	// ——§3.2 表 3 注「登记自由」，仅非空格式校验，且该校验主责在 B1-4 中间件，
	// store 层同构兜底——projects.go 空 code 防御惯例）。
	ErrSessionInvalid = errors.New("会话参数无效")
	// ErrSessionNotFound 按 id 定位的会话行不存在。
	ErrSessionNotFound = errors.New("会话不存在")
)

// Session sessions 表一行 + 失联计算列（§3.2 表 3 + §7.2）。
type Session struct {
	ID          int64
	ProjectID   int64
	ColumnID    int64
	ProjectCode string // JOIN projects 装配（#27 响应 project 字段）；UpsertSession 返回值为空串（不 JOIN）
	ColumnCode  string // JOIN columns 装配（#27 响应 column 字段；GetSessionByName 供 chat archived 判定错误信息）；同上
	// ColumnStatus 目标栏目状态：仅 GetSessionByName 装配（B2-3 chat 形态
	// 目标栏目 archived 判定用，AC2.3），其余路径空串——零值空串表示「未装配」
	// 而非 active，消费方注意区分（同 Alive 的未判定语义）。
	ColumnStatus string
	Name         string // --session 显式名（实体四元组之一）
	Role         string // controller / executor / …（不枚举硬校验，§3.2 表 3 注）
	LastSeenAt   string // 心跳时间戳（服务端时间）
	CreatedAt    string // ISO8601 UTC（首插时刻，upsert 不变）
	// Alive 失联计算列（§7.2 读时计算不落库）：now-last_seen_at ≤ 阈值=在线。
	// 仅 GetSession/ListSessions 路径计算；UpsertSession 返回值不计算，
	// 其零值 false 表示「未判定」而非「失联」——消费方注意区分。
	Alive bool
}

// SessionUpsert upsert 结果：upsert 后库中行 + 事件标记（B1-4 中间件审计分支判据）。
type SessionUpsert struct {
	Session Session // upsert 后库中真实行（ProjectCode/ColumnCode/Alive 不装配，见各字段注）
	// Created 本次为新插入（首调=隐式注册，T1）——中间件据此写 audit
	// session.auto_register；同秒内同四元组的第二次调用不会误报（标记来自
	// upsert 前旧行探测，见 UpsertSession 实现注）。
	Created bool
	// RoleChanged role 相对 upsert 前被覆盖（D5：静默覆盖+强制审计）——中间件
	// 据此写 role-change 审计；同 role 稳态重调不置位（不重复审计）。
	RoleChanged bool
	// OldRole upsert 前的 role（RoleChanged=true 时为旧值，供 detail 记
	// before/after）；Created=true 或未变更时空串。
	OldRole string
}

// sessionColumns SELECT 列清单（GetSession/ListSessions 共用，与 scanSession 的
// Scan 顺序一一对应）。末列为失联计算列（§3.6 失联判定 SQL 原样改造：
// strftime 秒差 > COALESCE(项目级阈值, 服务默认) = 失联，取反即 Alive；
// §7.2 判定为严格大于，此处 <= 即在线）。COALESCE 对 NOT NULL DEFAULT 900 的
// heartbeat_timeout_sec 恒取列值（B1-1 已核实），照 §3.6 原样保留，冗余无害。
// 注意：该常量含 2 个占位符（now、defaultTimeoutSec），调用方 Query 参数须以
// [now, defaultTimeoutSec, ...] 开头——占位符按 SQL 文本出现顺序绑定。
// now 须为 strftime 可解析的时间文本（ISO8601 UTC，types.NowUTC 口径）。
const sessionColumns = `s.id, s.project_id, s.column_id, p.code, c.code,
       s.name, s.role, s.last_seen_at, s.created_at,
       (strftime('%s', ?) - strftime('%s', s.last_seen_at))
         <= COALESCE(p.heartbeat_timeout_sec, ?)`

// sessionFrom 失联计算列的 JOIN 主体（§3.6 原样：JOIN projects 取阈值/code、
// JOIN columns 取 code；WHERE p.status = 'active'——archived 项目会话不列，
// §7.2「归档不再判定展示」）。
const sessionFrom = `FROM sessions s
       JOIN projects p ON p.id = s.project_id
       JOIN columns c ON c.id = s.column_id
       WHERE p.status = 'active'`

// scanSession 从一行解出 Session（alive 0/1 经 int 中转转 bool——SQLite 布尔
// 表达式返回整数，database/sql 不支持 int64 直 Scan 到 bool）。
func scanSession(scan func(dest ...any) error) (Session, error) {
	var se Session
	var aliveInt int
	err := scan(&se.ID, &se.ProjectID, &se.ColumnID, &se.ProjectCode, &se.ColumnCode,
		&se.Name, &se.Role, &se.LastSeenAt, &se.CreatedAt, &aliveInt)
	if err != nil {
		return Session{}, err
	}
	se.Alive = aliveInt == 1
	return se, nil
}

// UpsertSession 会话隐式注册/心跳刷新（§7.1 数据面，T1）：
//
//	INSERT (project,column,name,role,last_seen_at=now,created_at=now)
//	ON CONFLICT(project_id,column_id,name) DO UPDATE
//	  SET last_seen_at=excluded.last_seen_at, role=excluded.role
//
// 同四元组换机重开=同实体幂等（AC12.3）；同名换 role 静默覆盖（D5）。
// 返回事件标记（SessionUpsert.Created/RoleChanged/OldRole）供 B1-4 中间件
// 写审计分支（首次→session.auto_register；变更→role-change，detail 记 before/after）。
//
// 实现偏离说明（§7.1 SQL 原样保留为事务第 ② 条；为什么多一条探测）：
// 实测 modernc/sqlite 的 RETURNING 无法引用修改前值（子查询读到的恒为修改后
// 行——探针验证更新路径 prev=新值），而 D5 role-change 审计必须记 before，
// 故 upsert 前须先探测旧行。事务两语句原子（单连接池 §3.1 第 8 条 + 事务，
// 探测与 upsert 间无竞态）。往返账影响（b1-spec §七「中间件每请求固定 ≤3 语句」）：
// 稳态心跳请求 = 1 查 project/column + 2（本函数）= 3 达标；首次/role 变更
// 事件路径 = +1 audit INSERT = 4（低频事件，非每请求形态）。
func (s *Store) UpsertSession(projectID, columnID int64, name, role string) (SessionUpsert, error) {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(role) == "" {
		return SessionUpsert{}, ErrSessionInvalid
	}
	now := types.NowUTC()
	tx, err := s.DB.BeginTx(context.Background(), nil)
	if err != nil {
		return SessionUpsert{}, fmt.Errorf("store: 开启会话 upsert 事务失败: %w", err)
	}
	// Commit 后 Rollback 返回 ErrTxDone，忽略无害——错误路径靠它回滚。
	defer func() { _ = tx.Rollback() }()

	// ① 旧行探测：拿 upsert 前 role（D5 before 值）与存在性（首调判定）。
	//    M-52 P3② 起取全行——跳写分支（DO UPDATE WHERE false → RETURNING 零行，
	//    SQLite 实证不返回旧行）回落构造返回面用。
	var oldRole sql.NullString
	var oldRow Session
	err = tx.QueryRow(
		`SELECT id, project_id, column_id, name, role, last_seen_at, created_at
		 FROM sessions WHERE project_id = ? AND column_id = ? AND name = ?`,
		projectID, columnID, name,
	).Scan(&oldRow.ID, &oldRow.ProjectID, &oldRow.ColumnID, &oldRow.Name, &oldRow.Role, &oldRow.LastSeenAt, &oldRow.CreatedAt)
	oldExists := true
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return SessionUpsert{}, fmt.Errorf("store: 探测会话 %q 旧值失败: %w", name, err)
		}
		oldExists = false
	}
	if oldExists {
		oldRole = sql.NullString{String: oldRow.Role, Valid: true}
	}

	// ② §7.1 upsert SQL + RETURNING 返回库中真实行（模板惯例）。
	//    M-52 P3② 幂等收敛：DO UPDATE 加 WHERE（last_seen 与 role 均无差异时跳
	//    写）——面板/MCP 轮询双请求（摘要+事件）同拍到达各自触发中间件 upsert，
	//    last_seen_at 副作用双计（写放大）；NowUTC 秒级精度下同拍双请求 excluded
	//    值相同 → 第二次跳写（副作用一次）。行为面=心跳语义不变：同秒双写与单写
	//    对失联判定零差异；role 差异（D5 静默覆盖）与跨秒心跳刷新均命中 WHERE
	//    照常生效。跳写分支 RETURNING 零行（SQLite 实证：WHERE false 整个 DO
	//    UPDATE 跳过）——此时库中行内容=入参内容（跳写条件=两列皆同值），回落
	//    ①探测行构造返回（role/last_seen 取入参同值，created_at 取库中首插真值），
	//    upsert 语义「返回库中真实行」零破坏；Created/RoleChanged 判定走①探测
	//    不受影响。
	//    project_id/column_id 不存在时 FK 约束失败（foreign_keys=ON）原样包装——
	//    中间件先行校验存在性（§7.1 步骤 1），此处为数据面兜底。
	row := tx.QueryRow(
		`INSERT INTO sessions (project_id, column_id, name, role, last_seen_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(project_id, column_id, name) DO UPDATE
		   SET last_seen_at = excluded.last_seen_at, role = excluded.role
		   WHERE sessions.last_seen_at <> excluded.last_seen_at
		      OR sessions.role <> excluded.role
		 RETURNING id, project_id, column_id, name, role, last_seen_at, created_at`,
		projectID, columnID, name, role, now, now,
	)
	var got Session
	err = row.Scan(&got.ID, &got.ProjectID, &got.ColumnID, &got.Name, &got.Role, &got.LastSeenAt, &got.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		// 跳写分支（幂等命中）：无旧行时理论不可达（首插必走 INSERT 命中
		// RETURNING）——防御面回落零值行构造（数据面兜底惯例）。
		if !oldExists {
			return SessionUpsert{}, fmt.Errorf("store: upsert 会话 %q 跳写且无旧行（不可达态）", name)
		}
		got = Session{
			ID: oldRow.ID, ProjectID: oldRow.ProjectID, ColumnID: oldRow.ColumnID,
			Name: oldRow.Name, Role: role, LastSeenAt: now, CreatedAt: oldRow.CreatedAt,
		}
	} else if err != nil {
		return SessionUpsert{}, fmt.Errorf("store: upsert 会话 %q 失败: %w", name, err)
	}
	if err := tx.Commit(); err != nil {
		return SessionUpsert{}, fmt.Errorf("store: 提交会话 upsert 事务失败: %w", err)
	}

	up := SessionUpsert{Session: got}
	switch {
	case !oldRole.Valid:
		up.Created = true // 首调=隐式注册（T1）
	case oldRole.String != role:
		up.RoleChanged = true // D5：role 静默覆盖
		up.OldRole = oldRole.String
	}
	return up, nil
}

// ProjectColumnRef 会话心跳前置查询结果（§7.1 步骤 1 数据面）：两 id 供
// UpsertSession 定位，两 status 原样返回供调用方按批次口径裁量——B1-4 中间件
// 不消费 status（archived 放行，b1-spec §二），B2 若裁中间件挡 archived 直接取用。
type ProjectColumnRef struct {
	ProjectID     int64
	ProjectStatus string // active | archived（不筛，原样返回）
	ColumnID      int64
	ColumnStatus  string // 同上
}

// GetProjectColumnForSession 会话中间件存在性前置查询（§7.1 步骤 1）：按
// （项目 code, 栏目 code）一条 LEFT JOIN 同时定位两行（b1-spec §七往返账
// 「1 查 project/column，可一条 JOIN 取两行」——404 分歧判定在 JOIN 空值上
// 完成，无第二次查询）：
//   - 项目 code 未命中（外层行缺失）→ ErrProjectNotFound（404 project_not_found）；
//   - 项目命中但栏目未命中（JOIN 条件限定 c.project_id = p.id，跨项目同 code
//     栏目不误串）→ ErrColumnNotFound（404 column_not_found）；
//   - 不筛 status：archived 行原样返回（b1-spec §二「中间件只挡不存在→404，
//     archived 409 拒绝归 B2 动作端点」）。
//
// 归档说明：放 sessions.go 追加而非新开文件——本函数是 §7.1 会话心跳链路的
// 第 1 步数据面（UpsertSession 的前置），同域同文件（base.md §4.8 一域一文件）；
// CRUD SQL 集中 store 包纪律不变（store/doc.go）。
func (s *Store) GetProjectColumnForSession(projectCode, columnCode string) (ProjectColumnRef, error) {
	var (
		projectID, columnID         sql.NullInt64
		projectStatus, columnStatus sql.NullString
	)
	err := s.DB.QueryRow(
		`SELECT p.id, p.status, c.id, c.status
		 FROM projects p
		 LEFT JOIN columns c ON c.project_id = p.id AND c.code = ?
		 WHERE p.code = ?`,
		columnCode, projectCode,
	).Scan(&projectID, &projectStatus, &columnID, &columnStatus)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ProjectColumnRef{}, fmt.Errorf("store: 查询会话前置项目/栏目失败: %w", err)
	}
	// ErrNoRows 与 projectID 无效同映射（前者=外层 0 行；后者理论冗余兜底，
	// LEFT JOIN 外层行存在则 id 恒非 NULL）。
	if !projectID.Valid {
		return ProjectColumnRef{}, fmt.Errorf("%w: %s", ErrProjectNotFound, projectCode)
	}
	if !columnID.Valid {
		return ProjectColumnRef{}, fmt.Errorf("%w: 项目 %s 栏目 %s", ErrColumnNotFound, projectCode, columnCode)
	}
	return ProjectColumnRef{
		ProjectID:     projectID.Int64,
		ProjectStatus: projectStatus.String,
		ColumnID:      columnID.Int64,
		ColumnStatus:  columnStatus.String,
	}, nil
}

// SenderRef 消息发送方装配面（#10 poll 响应 sender:{session,role,column} 数据源，
// B2-4）：五要素之 sender 身份三件（AC8.4）。
type SenderRef struct {
	Session string // 发送方会话名（sessions.name）
	Role    string // 发送方角色（sessions.role）
	Column  string // 发送方栏目 code（columns.code）
}

// GetSendersByIDs 按 id 批量装配发送方（poll 响应 sender 三件，B2-4）：一条
// JOIN IN 查询取回本批消息的 distinct 发送方（§3.7 往返账「无逐行循环」——
// 调用方按消息条数内 distinct id 传入，本函数再去重防重复占位）。未命中的 id
// 不入 map（sender_session_id=0=系统/看板发送的弱关联语义，消费方零值兜底），
// 不报错——装配缺失非数据错误。
func (s *Store) GetSendersByIDs(ids []int64) (map[int64]SenderRef, error) {
	out := make(map[int64]SenderRef, len(ids))
	uniq := ids[:0:0] // 复制去重（capacity 0 新底层数组，不改写入参）
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return out, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?, ", len(uniq)), ", ")
	args := make([]any, len(uniq))
	for i, id := range uniq {
		args[i] = id
	}
	rows, err := s.DB.Query(
		`SELECT s.id, s.name, s.role, c.code
		 FROM sessions s
		 JOIN columns c ON c.id = s.column_id
		 WHERE s.id IN (`+placeholders+`)`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("store: 批量装配发送方失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var ref SenderRef
		if err := rows.Scan(&id, &ref.Session, &ref.Role, &ref.Column); err != nil {
			return nil, fmt.Errorf("store: 扫描发送方行失败: %w", err)
		}
		out[id] = ref
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: 遍历发送方行失败: %w", err)
	}
	return out, nil
}

// SessionColumnRef 同名歧义候选行引用（M-42 AmbiguousSessionError 清单元素）：
// 会话名+所属栏目 code，供 handler 渲染「名称@栏目code」候选清单（409
// session_ambiguous 消息体，风格对齐 agent_conflict 名单）。
type SessionColumnRef struct {
	Name       string
	ColumnCode string
}

// AmbiguousSessionError 多栏同名会话解析歧义（M-42，b2-T1 绿笔新增）：项目内
// 同名会话 ≥2 行且栏位偏好锚未命中时由 GetSessionByName 返回，取代旧版
// 「ORDER BY id LIMIT 1 最早行静默胜出」（病灶=watch 哨兵 chat 命中静默失效，
// bf51ef8 立档）。消费方用 errors.As(*AmbiguousSessionError) 特判→409
// session_ambiguous（additive 新码，§2.4 409 族，b2/M-42）。
//
// 不进 writeStoreError 默认映射（同 ErrSessionNotFound 先例——后者由 chat
// 形态 handler errors.Is 专属口消费，write_store_error_test.go 清单二刻意不
// 映射落 default 500）：本类型带结构化候选清单，错误→HTTP 语义的映射分场景
// （send chat 项目内/跨项目文案不同、消费视角又异），通用映射无法承载；两既有
// 调用点均特判，未来未特判调用点落 default 500 兜底（slog 带全文可排查）。
// Error() 文案含会话名、候选数与候选清单（500 兜底与日志场景的自足描述）。
type AmbiguousSessionError struct {
	Name string             // 歧义会话名
	Refs []SessionColumnRef // 项目内全部同名行候选（s.id 注册序）
}

func (e *AmbiguousSessionError) Error() string {
	items := make([]string, len(e.Refs))
	for i, r := range e.Refs {
		items[i] = r.Name + "@" + r.ColumnCode
	}
	return fmt.Sprintf("会话 %q 存在 %d 个同名会话（%s），无栏位锚不可定位", e.Name, len(e.Refs), strings.Join(items, "、"))
}

// GetSessionByName 按（项目 id, 栏位偏好, 会话名）定位目标会话（§2.2 #9 chat
// 形态数据面，B2-3；M-42 消歧改造）：send handler 用其 id/target_session_id 与
// column_id（chat 消息归属=目标会话栏目，§3.2 表 5 注），并随同一查询带回目标
// 栏目 code/status 供 handler 判 archived→409 column_archived（AC2.3——不带回
// 则 chat 缺目标栏目归档校验，消息会落进 archived 栏目且 poll 可拉；一次 JOIN
// 带回，免第二次域读往返）。
//
// 解析口径四态（M-42 定案，取代旧版「(project_id,name) 无栏位约束+ORDER BY id
// LIMIT 1 最早行静默胜出」）：
//   - 偏好命中：preferColumnID>0 时先查 (project_id, column_id, name) 三元组
//     （UNIQUE 约束保单行）——命中即用不查全项目（发送方所在栏优先匹配：同名
//     会话在多栏注册时，发送方栏内同名行即意图目标）；
//   - 回落单行：偏好未命中（或 preferColumnID<=0=无偏好锚，跨项目变体用——
//     发送方栏不在目标项目域）→ 查全项目同名行，恰 1 行 → 命中（旧行为在单行
//     场景的逐字节不变，红笔锚 5 负面锚守）；
//   - 歧义：全项目同名 ≥2 行 → 返回 *AmbiguousSessionError（含候选清单，handler
//     特判 409 session_ambiguous 显式报错，不再静默取最早行）；
//   - 未存在：0 行 → ErrSessionNotFound（%w 包装文案照旧，handler 映射 404
//     target_session_not_found 专属口，不经 writeStoreError——
//     write_store_error_test.go 清单二口径）。
//
// DB 往返账（热路径知情权衡）：偏好命中=1 SELECT（与旧版单查询持平，零变化）；
// 仅未命中路径 +1 SELECT（偏好查询落空后再发回落查询），与 M-41 poll 404 错误
// 分支 +1 SELECT 同型——错误/未命中分支非热路径，换歧义显式化知情接受。
// 不复用 sessionColumns/sessionFrom：后者筛 p.status='active' 且带失联计算列
// 占位符，而本查询须能定位 archived 栏目中的会话（先 404 存在性、后 409 归档，
// 存在性优先）且保持最轻读面（不 JOIN projects、不算失联列；FK 保证栏目行
// 存在，INNER JOIN 不丢行）。两段查询（偏好三元组/回落全项目）SELECT 面一致
// （id/column_id/name + JOIN columns 带回 code/status），回落单行命中与偏好
// 命中返回同一装配形态。
func (s *Store) GetSessionByName(projectID, preferColumnID int64, name string) (Session, error) {
	if preferColumnID > 0 {
		var se Session
		err := s.DB.QueryRow(
			`SELECT s.id, s.column_id, s.name, c.code, c.status
			 FROM sessions s
			 JOIN columns c ON c.id = s.column_id
			 WHERE s.project_id = ? AND s.column_id = ? AND s.name = ?`,
			projectID, preferColumnID, name,
		).Scan(&se.ID, &se.ColumnID, &se.Name, &se.ColumnCode, &se.ColumnStatus)
		if err == nil {
			return se, nil // 偏好命中即用，不查全项目（热路径 1 SELECT 零变化）
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Session{}, fmt.Errorf("store: 按栏位偏好查询会话 %q 失败: %w", name, err)
		}
		// 偏好未命中 → 回落全项目同名行解析（下方）。
	}
	rows, err := s.DB.Query(
		`SELECT s.id, s.column_id, s.name, c.code, c.status
		 FROM sessions s
		 JOIN columns c ON c.id = s.column_id
		 WHERE s.project_id = ? AND s.name = ?
		 ORDER BY s.id`,
		projectID, name,
	)
	if err != nil {
		return Session{}, fmt.Errorf("store: 按名查询会话 %q 失败: %w", name, err)
	}
	defer rows.Close()
	var (
		first Session // 恰 1 行时的命中行（=旧行为 ORDER BY id LIMIT 1 的唯一行）
		refs  []SessionColumnRef
		n     int
	)
	for rows.Next() {
		var se Session
		if err := rows.Scan(&se.ID, &se.ColumnID, &se.Name, &se.ColumnCode, &se.ColumnStatus); err != nil {
			return Session{}, fmt.Errorf("store: 扫描同名会话行 %q 失败: %w", name, err)
		}
		n++
		if n == 1 {
			first = se
		}
		refs = append(refs, SessionColumnRef{Name: se.Name, ColumnCode: se.ColumnCode})
	}
	if err := rows.Err(); err != nil {
		return Session{}, fmt.Errorf("store: 遍历同名会话行 %q 失败: %w", name, err)
	}
	switch n {
	case 0:
		return Session{}, fmt.Errorf("%w: 项目 id=%d 会话 %q", ErrSessionNotFound, projectID, name)
	case 1:
		return first, nil
	default:
		return Session{}, &AmbiguousSessionError{Name: name, Refs: refs}
	}
}

// SessionNameRole 会话名+角色二元组（chat 404 近邻建议段数据面，b4-T3/R3——
// 仅建议文案消费，无需 Session 全字段）。
type SessionNameRole struct {
	Name string
	Role string
}

// ListSessionNamesForHint 目标域会话名清单（#9 chat 404 target_session_not_found
// 近邻建议段数据面，b4-T3/R3，只读零写路径）：columnID<=0=不限栏目（跨项目
// 变体退化口径，见 handler 调用点注释）。全量不判活——纠名场景失联/历史会话名
// 同样有参考价值，且免 JOIN projects 判活谓词读面最轻（GetSessionByName 同
// 论证）；不筛栏目 status（解析域项目恒 active 由 handler 上游域校验保证，
// archived 栏目中的会话名作纠名参考仍有效）；ORDER BY s.id 注册序稳定（截断
// 确定性：spec 未定义近邻排序判据，从简不引入相似度排序——裁量①同风格）；
// LIMIT 由调用方注入（server 侧 ≤5；limit<=0 兜底回默认 5——SQLite LIMIT
// 负值=无限制，防未来调用方传 0 变全量清单）。
// 择型留痕（b4-plan T3「store 加同栏目会话名清单查询（或复用既有 ListSessions
// 过滤，执行者择一留痕）」）：ListSessions 取全字段+失联计算列（须 now/timeout
// 参数）+全项目行取回再由调用方内存过滤栏目，读面超重；本查询两列+SQL LIMIT
// 截断，故新增轻查询不复用。空结果返回非 nil 空切片（ListSessions 惯例）。
func (s *Store) ListSessionNamesForHint(projectID, columnID int64, limit int) ([]SessionNameRole, error) {
	if limit <= 0 {
		limit = 5
	}
	q := `SELECT s.name, s.role FROM sessions s WHERE s.project_id = ?`
	args := []any{projectID}
	if columnID > 0 {
		q += ` AND s.column_id = ?`
		args = append(args, columnID)
	}
	q += ` ORDER BY s.id LIMIT ?`
	args = append(args, limit)
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: 查询近邻建议会话清单失败: %w", err)
	}
	defer rows.Close()
	out := make([]SessionNameRole, 0)
	for rows.Next() {
		var n SessionNameRole
		if err := rows.Scan(&n.Name, &n.Role); err != nil {
			return nil, fmt.Errorf("store: 扫描近邻建议会话行失败: %w", err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: 遍历近邻建议会话清单失败: %w", err)
	}
	return out, nil
}

// GetSession 按 id 单查（JOIN 装配项目/栏目 code + 失联计算列）。
// now=判定基准时刻（ISO8601 UTC，注入参数——读路径非写入时间戳，服务端聚合
// 场景多处查询共享同一 now 保一致性）；defaultTimeoutSec=服务配置
// session.heartbeat_timeout_sec（config 注入，§7.2）。未命中返回 ErrSessionNotFound。
func (s *Store) GetSession(id int64, now string, defaultTimeoutSec int) (Session, error) {
	row := s.DB.QueryRow(
		`SELECT `+sessionColumns+` `+sessionFrom+` AND s.id = ?`,
		now, defaultTimeoutSec, id,
	)
	se, err := scanSession(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, fmt.Errorf("%w: id=%d", ErrSessionNotFound, id)
	}
	if err != nil {
		return Session{}, fmt.Errorf("store: 查询会话 id=%d 失败: %w", id, err)
	}
	return se, nil
}

// ListSessions 会话列表（#27 数据面）：projectCode 空=全部项目，非空按项目过滤
// （未命中返回 ErrProjectNotFound，对齐 ListColumns 惯例）；仅列 active 项目
// （sessionFrom，§3.6 原样）；按 created_at,id 稳定升序（§3.1 第 1 条）；
// 空结果返回非 nil 空切片（JSON 序列化 null 防线）。
func (s *Store) ListSessions(projectCode, now string, defaultTimeoutSec int) ([]Session, error) {
	q := `SELECT ` + sessionColumns + ` ` + sessionFrom
	args := []any{now, defaultTimeoutSec}
	if projectCode != "" {
		p, err := s.GetProjectByCode(projectCode)
		if err != nil {
			return nil, err
		}
		q += ` AND s.project_id = ?`
		args = append(args, p.ID)
	}
	q += ` ORDER BY s.created_at, s.id`
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: 查询会话列表失败: %w", err)
	}
	defer rows.Close()
	out := make([]Session, 0)
	for rows.Next() {
		se, err := scanSession(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: 扫描会话行失败: %w", err)
		}
		out = append(out, se)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: 遍历会话列表失败: %w", err)
	}
	return out, nil
}

// AliveSession 目标格子一个活会话的数据面（#9 agent_conflict 409 清障段数据源，
// b2-T2/R4——last_seen 扩展择「结构体化」：并行切片需调用方按下标对齐两数组，
// 结构体自携带对齐关系）。ID=sessions 行主键（409 自指判定消费，b2-T7/M-43②：
// 名单含发送方自己按会话 id 精确判定——发送方行=心跳中间件本请求刚 upsert 的行，
// 名字同名但属目标域独立行的 id≠发送方 id 不触发）；Name 供名单+清障段逐会话行；
// LastSeenAt=心跳时间戳原文（ISO8601 UTC）；ElapsedSec=now−last_seen 秒差（判活
// 谓词同款 strftime 算式于同一查询带回——展示值与判活值零漂移，handler 免二次
// 解析）；TimeoutSec=判活所用项目级有效阈值 COALESCE(p.heartbeat_timeout_sec,
// 服务默认)（eta 数据源，eta=TimeoutSec−ElapsedSec；格子限单项目，逐行恒同值，
// 随查询带回免第二条域读）。
type AliveSession struct {
	ID         int64
	Name       string
	LastSeenAt string
	ElapsedSec int
	TimeoutSec int
}

// ListAliveSessionNames 目标 (project, column, role) 格子的活会话清单（#9
// direct agent_conflict 拦截数据面，2026-10-03 增补令·role 规约闸）：活=last_seen
// 在失联阈值内，与 GetSession/ListSessions 失联计算列完全同口径（同 strftime
// 秒差算式 + COALESCE(项目级阈值, 服务默认) + p.status='active' 过滤，防口径
// 漂移；阈值 JOIN projects 取列值，sessionColumns 同款）。一条查询同时供
// COUNT（len 返回值）、名单与 b2-T2/R4 清障段（last_seen/秒差/阈值）三用
// （增补令「store 侧一条 COUNT」——往返账 send 读侧 +1 条不变）。不 JOIN
// columns：本查询不取栏目列，轻读面（FK 保证 sessions.column_id 有效行存在，
// 省略 INNER JOIN 不丢行，GetSessionByName 同论证）。空格子返回非 nil 空切片
// （ListSessions 惯例，防 nil 语义混淆）；ORDER BY s.id 稳定序 = 名单与清障段
// 逐会话行顺序均确定。
//
// 返回形态变更留痕（b2-T2/R4，2026-10-25）：[]string → []AliveSession。全仓
// 调用方先经 grep 核实=唯一生产调用点 handler_messages_send.go 409 分支（随
// 本批同步适配）；测试侧仅注释提及，无调用。
//
// 返回形态变更留痕（b2-T7/M-43②，2026-11-12）：AliveSession 增 ID 字段、SELECT
// 增 s.id 带回（Scan 同步）——additive 非破坏（唯一生产调用点同上；测试侧
// TestListAliveSessionNamesLastSeen 整结构体相等比较随本批如实适配补 ID，
// 断言语义零变化）。
func (s *Store) ListAliveSessionNames(projectID, columnID int64, role, now string, defaultTimeoutSec int) ([]AliveSession, error) {
	rows, err := s.DB.Query(
		`SELECT s.id, s.name, s.last_seen_at,
	       (strftime('%s', ?) - strftime('%s', s.last_seen_at)),
	       COALESCE(p.heartbeat_timeout_sec, ?)
		 FROM sessions s
		 JOIN projects p ON p.id = s.project_id
		 WHERE p.status = 'active'
		   AND s.project_id = ? AND s.column_id = ? AND s.role = ?
		   AND (strftime('%s', ?) - strftime('%s', s.last_seen_at))
		         <= COALESCE(p.heartbeat_timeout_sec, ?)
		 ORDER BY s.id`,
		now, defaultTimeoutSec, projectID, columnID, role, now, defaultTimeoutSec,
	)
	if err != nil {
		return nil, fmt.Errorf("store: 查询目标格子活会话失败: %w", err)
	}
	defer rows.Close()
	out := make([]AliveSession, 0)
	for rows.Next() {
		var a AliveSession
		if err := rows.Scan(&a.ID, &a.Name, &a.LastSeenAt, &a.ElapsedSec, &a.TimeoutSec); err != nil {
			return nil, fmt.Errorf("store: 扫描活会话行失败: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: 遍历活会话行失败: %w", err)
	}
	return out, nil
}
