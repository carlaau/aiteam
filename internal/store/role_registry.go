package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// role_registry 预登记表访问层（M-55，task-target-register T1）：
// 格=预登记资源（户口本，总控=户籍警）——登记合法 (项目,栏目,role) 格清单，
// 声明端/投递端双校验共用判定源。表 DDL 单源在迁移 v6（store.go migrations
// append-only 追加，IF NOT EXISTS 幂等），不入 schema.sql（v1 冻结基线存量库
// 永不重跑，v5 keeper_runs 惯例沿用）。

// ErrRoleInvalid role 参数无效（空白/纯空白——handler TrimSpace 前置，store 兜底
// 同防线，形态校验 controller/executor/executor_ 前缀归服务端中间件①′不在此层）。
var ErrRoleInvalid = errors.New("role 参数无效")

// RoleRegistryEntry role_registry 行（role list 输出+登记返回）。
type RoleRegistryEntry struct {
	ID        int64  `json:"id"`
	Role      string `json:"role"`
	Session   string `json:"session"`    // 登记时默认会话名（观测/教学面，可空）
	CreatedAt string `json:"created_at"` // 服务端时间（首次登记时刻，幂等重放不刷）
}

// RegisterRole 登记合法格（幂等）：同 (project_id,column_id,role) 键命中返回
// 既有行（created=false，零写——首登 created_at 保留）+created=true 新插。
// M-58 幂等补绑例外：既有行 session 为空（role 格先登记）且本次 session 非空
// 时补绑窗名（UPDATE 单列——「格先登记、窗后绑定」两步走动线；一格一人闸在
// handler 层上游已拦「非空→非空」换绑，本分支只放行空→非空的信息增量）。
// 空白 role 本地拒 ErrRoleInvalid；幽灵 project/column id 由 FK 兜底拒
// （handler 先行解析 404 project_not_found/column_not_found，本层防御性收尾）。
func (s *Store) RegisterRole(projectID, columnID int64, role, session, now string) (RoleRegistryEntry, bool, error) {
	role = strings.TrimSpace(role)
	if role == "" {
		return RoleRegistryEntry{}, false, fmt.Errorf("%w: role 为空", ErrRoleInvalid)
	}
	session = strings.TrimSpace(session)

	// 幂等前置查（哨兵 register 200 幂等同姿态：零写语义只有前置查能表达）。
	var existing RoleRegistryEntry
	err := s.DB.QueryRow(
		`SELECT id, role, session, created_at FROM role_registry
		 WHERE project_id = ? AND column_id = ? AND role = ?`,
		projectID, columnID, role,
	).Scan(&existing.ID, &existing.Role, &existing.Session, &existing.CreatedAt)
	if err == nil {
		if existing.Session == "" && session != "" {
			// M-58 幂等补绑：空窗 role 格补绑窗名（一格一人闸上游保证 existing
			// 非空窗时进不到这里——handler 先拒第二窗名）。
			if _, err := s.DB.Exec(`UPDATE role_registry SET session = ? WHERE id = ?`, session, existing.ID); err != nil {
				return RoleRegistryEntry{}, false, fmt.Errorf("store: 窗名补绑失败: %w", err)
			}
			existing.Session = session
			return existing, false, nil
		}
		if existing.Session != "" && session == "" {
			// M-58 审查 P2-1（Phase B T7）撤绑：已绑窗名格以空 session 显式清空
			// 放行——「撤旧绑新」换名动线的命令面（原幂等零写静默 no-op=教学句
			// 指向不存在操作死路）。清空即放行无欠账前置核（预审定案：欠账归格
			// 〔ack_positions consumer=role〕不归窗名登记——撤绑不动格/不动
			// sessions 行/位点欠账零丢失；撤绑不动 session_bindings 绑定表独立
			// 权威，P2-6 定案，文案提示归 handler 面）。
			if _, err := s.DB.Exec(`UPDATE role_registry SET session = '' WHERE id = ?`, existing.ID); err != nil {
				return RoleRegistryEntry{}, false, fmt.Errorf("store: 窗名撤绑失败: %w", err)
			}
			existing.Session = ""
			return existing, false, nil
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return RoleRegistryEntry{}, false, fmt.Errorf("store: 预登记幂等查询失败: %w", err)
	}

	res, err := s.DB.Exec(
		`INSERT INTO role_registry (project_id, column_id, role, session, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		projectID, columnID, role, session, now,
	)
	if err != nil {
		return RoleRegistryEntry{}, false, fmt.Errorf("store: 预登记 role=%s 失败: %w", role, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return RoleRegistryEntry{}, false, fmt.Errorf("store: 读取预登记自增 id 失败: %w", err)
	}
	return RoleRegistryEntry{ID: id, Role: role, Session: session, CreatedAt: now}, true, nil
}

// ListRoleRegistry 某栏预登记清单（role list 观测面；created_at 升序稳定序）。
func (s *Store) ListRoleRegistry(projectID, columnID int64) ([]RoleRegistryEntry, error) {
	rows, err := s.DB.Query(
		`SELECT id, role, session, created_at FROM role_registry
		 WHERE project_id = ? AND column_id = ? ORDER BY created_at, id`,
		projectID, columnID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: 预登记清单查询失败: %w", err)
	}
	defer rows.Close()
	var out []RoleRegistryEntry
	for rows.Next() {
		var e RoleRegistryEntry
		if err := rows.Scan(&e.ID, &e.Role, &e.Session, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: 扫描预登记行失败: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// RoleKnown 双轨判存（方案 c，任务书定案）：该 role 在该栏「出现过」=
// role_registry 有预登记行（登记面）∪ sessions 有历史行（存量面，含已失联死行
// ——历史出现即幂等放行，升级后现役窗零打断）；双轨皆无=false（错名新格，
// 声明端 role_not_registered / 投递端 target_not_found 的判定源）。空 role 快速
// 短路 false（零查库——错误形态不发读往返）。
func (s *Store) RoleKnown(projectID, columnID int64, role string) (bool, error) {
	role = strings.TrimSpace(role)
	if role == "" {
		return false, nil
	}
	var hit int
	// registry 优先（预登记主干，索引点查）；UNION 亦可但两语句语义分立可读性优先
	// （库单连接池串行，两查询无并发代价差）。
	err := s.DB.QueryRow(
		`SELECT 1 FROM role_registry WHERE project_id = ? AND column_id = ? AND role = ?`,
		projectID, columnID, role,
	).Scan(&hit)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("store: 预登记判存失败: %w", err)
	}
	err = s.DB.QueryRow(
		`SELECT 1 FROM sessions WHERE project_id = ? AND column_id = ? AND role = ? LIMIT 1`,
		projectID, columnID, role,
	).Scan(&hit)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("store: 存量判存失败: %w", err)
	}
	return false, nil
}

// ListKnownRoles 该栏已存在格清单：registry ∪ sessions 的 role 去重升序
// （声明端 role_not_registered 附清单教学+投递端 target_not_found 附近邻候选
// 兜底共用源——M-43 自指提示同款教育面）。
func (s *Store) ListKnownRoles(projectID, columnID int64) ([]string, error) {
	rows, err := s.DB.Query(
		`SELECT DISTINCT role FROM (
		   SELECT role FROM role_registry WHERE project_id = ? AND column_id = ?
		   UNION
		   SELECT role FROM sessions   WHERE project_id = ? AND column_id = ?
		 ) ORDER BY role`,
		projectID, columnID, projectID, columnID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: 格清单查询失败: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, fmt.Errorf("store: 扫描格清单行失败: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// WindowKnown 窗名白名单判存（M-58，task-session-register T1）：该窗名在同坐标
// 「出现过」=role_registry.session 有非空预登记行（登记面）∪ sessions.name 有
// 历史行（存量面）双轨任一命中——窗=总控预注册白名单制，未命中即拦
// （session_not_registered）。role 格登记（session 空值行）不参与窗名白名单
// （候裁 d：空值行仅参与 RoleKnown 格判存）。空 session 快速 false。
func (s *Store) WindowKnown(projectID, columnID int64, session string) (bool, error) {
	session = strings.TrimSpace(session)
	if session == "" {
		return false, nil
	}
	var hit int
	err := s.DB.QueryRow(
		`SELECT 1 FROM role_registry WHERE project_id = ? AND column_id = ? AND session <> '' AND session = ?`,
		projectID, columnID, session,
	).Scan(&hit)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("store: 预登记窗名判存失败: %w", err)
	}
	err = s.DB.QueryRow(
		`SELECT 1 FROM sessions WHERE project_id = ? AND column_id = ? AND name = ? LIMIT 1`,
		projectID, columnID, session,
	).Scan(&hit)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("store: 存量窗名判存失败: %w", err)
	}
	return false, nil
}

// RegisteredWindowOf 同坐标同 role 的已绑窗名（M-58 一格一人闸判定源，登记端
// 消费）：registry.session 非空行的 session 值；未绑=（"",false,nil）——role 格
// 预登记（session 空）不算窗名绑定。一格一人=同 role 至多一窗名，第二窗名登记
// 拒绝（session_window_conflict）；幂等重放同窗名由 RegisterRole 既有前置查放行。
func (s *Store) RegisteredWindowOf(projectID, columnID int64, role string) (string, bool, error) {
	role = strings.TrimSpace(role)
	if role == "" {
		return "", false, nil
	}
	var win string
	err := s.DB.QueryRow(
		`SELECT session FROM role_registry WHERE project_id = ? AND column_id = ? AND role = ? AND session <> ''`,
		projectID, columnID, role,
	).Scan(&win)
	if err == nil {
		return win, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("store: 已绑窗名查询失败: %w", err)
	}
	return "", false, nil
}

// ColumnHasAnyIdentity 空栏缝判定源（M-58 候裁 a 空栏缝制）：registry∪sessions
// 任一行=非空栏（全 role 含 controller 照判存）；双空=空栏（controller 首建
// bootstrap 缝放行——总控 role register 经 roles 完全豁免通道登记后，缝自然闭合）。
func (s *Store) ColumnHasAnyIdentity(projectID, columnID int64) (bool, error) {
	var hit int
	err := s.DB.QueryRow(
		`SELECT 1 FROM role_registry WHERE project_id = ? AND column_id = ? LIMIT 1`,
		projectID, columnID,
	).Scan(&hit)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("store: 预登记空栏判定失败: %w", err)
	}
	err = s.DB.QueryRow(
		`SELECT 1 FROM sessions WHERE project_id = ? AND column_id = ? LIMIT 1`,
		projectID, columnID,
	).Scan(&hit)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("store: 存量空栏判定失败: %w", err)
	}
	return false, nil
}
