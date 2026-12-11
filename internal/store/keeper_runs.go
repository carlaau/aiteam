package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"aiteam/internal/types"
)

// ---- b1-T2 keeper 回合登记表 CRUD（b1-spec R2/AC2，M-44）----
// 表 keeper_runs 由迁移 v5 单源建表（store.go migrations 末条；发布后整表增补
// 不入 schema.sql，v4 条目注释有完整论证）。keeper 进程经 db_path 直开 serve 库
// 读写本表（backup 子命令先例），T3/T4/T5 为消费方：登记/状态迁移归 spawn 链，
// MaxEventSeq/HasAnyRun/ListQueued/ListRunning 归主环与启动回收。

// keeper_runs 五态（b1-spec R2.2，自 zcode 七态裁剪）：queued=命中登记排队，
// running=回合在途；done/failed/skipped=终态（不可逆出，迟到的状态迁移由
// markKeeperRun 终态守卫拒绝）。
const (
	KeeperRunQueued  = "queued"
	KeeperRunRunning = "running"
	KeeperRunDone    = "done"
	KeeperRunFailed  = "failed"
	KeeperRunSkipped = "skipped"
)

// skipped 四分类（b1-spec R2.2/R4：recalled=撤回命中 / baseline=基线前积压 /
// consumed=起跑前已被前序回合消费 / ratelimit=超频命中）。
const (
	KeeperSkippedRecalled  = "recalled"
	KeeperSkippedBaseline  = "baseline"
	KeeperSkippedConsumed  = "consumed"
	KeeperSkippedRatelimit = "ratelimit"
)

// 批内逐消息分类标注（b1-spec R2.4 混合批：一条命中同时含撤回+基线前+可跑消息
// 时登记一条事件行，批内逐消息标分类；runnable=可跑子集进 prompt）。
const (
	SeqClassRecalled = "recalled"
	SeqClassBaseline = "baseline"
	SeqClassRunnable = "runnable"
)

// sentinel 错误族（调用方 errors.Is 判别；机械闸注释约定同 ErrInvalidSeq）。
var (
	// ErrKeeperRunDuplicate 幂等键冲突：同坐标四参+event_seq 已登记（UNIQUE 承载）。
	ErrKeeperRunDuplicate = errors.New("keeper 回合重复登记")
	// ErrKeeperRunNotFound 目标回合行不存在。
	ErrKeeperRunNotFound = errors.New("keeper 回合不存在")
	// ErrKeeperRunTerminal 终态守卫拒绝：done/failed/skipped 行不可再迁移
	// （含迟到回执——b1-spec R2.3 乐观并发终态守卫）。
	ErrKeeperRunTerminal = errors.New("keeper 回合已终态")
	// ErrKeeperRunInvalid 入参非法（坐标空值/event_seq 非正/pid 非正/枚举外取值）。
	ErrKeeperRunInvalid = errors.New("keeper 回合参数无效")
)

// SeqClass 批内逐消息分类标注元素（message_seqs JSON 数组项）。
type SeqClass struct {
	Seq   int64  `json:"seq"`
	Class string `json:"class"` // recalled / baseline / runnable
}

// KeeperRun keeper_runs 表一行（b1-spec R2.4 字段面）。MessageSeqs/BaselineSeq
// 为列的解码形态：message_seqs TEXT 存 JSON 数组、baseline_seq 可空列以 nil=
// 未取基线。
type KeeperRun struct {
	ID            int64
	Project       string // 坐标：项目 code
	ColumnCode    string // 坐标：栏目 code（列名避保留字 column）
	Session       string // 坐标：会话名
	Role          string // 坐标：角色
	EventSeq      int64  // 命中事件序号=该命中批次最大消息 seq（幂等键载体）
	State         string // 五态，终态不可逆
	SkippedReason string // state=skipped 非空：recalled/baseline/consumed/ratelimit
	FailReason    string // state=failed 非空（R5.1 失败分类）
	CliSessionID  string // 续接会话 id（R6）；被中断 running 行恒空
	PID           int64  // 回合进程树根 pid（R5 清扫消费；0=未起跑）
	Stdout        string // 回合产物落档同表
	Stderr        string
	MessageSeqs   []SeqClass // 批内逐消息 seq+分类（混合批一条事件行）
	Truncated     bool       // 截断独立标志（成功回合也可截断，不入失败分类）
	QueuedAt      string
	StartedAt     string
	FinishedAt    string
	BaselineSeq   *int64 // 登记时该坐标基线（nil=未取）
}

// KeeperRunInput 登记入参：queued 落表（InsertKeeperRun 单一插入形态），其余
// 字段（state/时间序/产物）一律经 Mark* 状态迁移落列，登记时不设。
type KeeperRunInput struct {
	Project     string
	ColumnCode  string
	Session     string
	Role        string
	EventSeq    int64
	MessageSeqs []SeqClass
	BaselineSeq *int64
}

// MarshalSeqClasses 批内 seq+分类清单序列化为 message_seqs 列文本（JSON 数组）。
// 空清单归一 "[]"（防 json.Marshal(nil) 落 "null"，与列 DEFAULT '[]' 同形）。
func MarshalSeqClasses(seqs []SeqClass) (string, error) {
	if len(seqs) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(seqs)
	if err != nil {
		return "", fmt.Errorf("store: 序列化批内消息 seq 清单失败: %w", err)
	}
	return string(b), nil
}

// UnmarshalSeqClasses message_seqs 列文本反序列化（空串兼容视为零元素——列缺省
// 为 '[]'，空串仅为防御形态）。
func UnmarshalSeqClasses(raw string) ([]SeqClass, error) {
	if raw == "" {
		return nil, nil
	}
	var seqs []SeqClass
	if err := json.Unmarshal([]byte(raw), &seqs); err != nil {
		return nil, fmt.Errorf("store: 解析批内消息 seq 清单 %q 失败: %w", raw, err)
	}
	return seqs, nil
}

// keeperRunSelectColumns keeper_runs 读面列清单（19 列，与 scanKeeperRun 位序
// 单源绑定；新列按需加位，机械可审同 scanMessage 惯例）。
const keeperRunSelectColumns = `id, project, column_code, session, role, event_seq,
 state, skipped_reason, fail_reason, cli_session_id, pid,
 stdout, stderr, message_seqs, truncated,
 queued_at, started_at, finished_at, baseline_seq`

// scanKeeperRun 从一行解出 KeeperRun（truncated INTEGER 0/1 扫 bool、baseline_seq
// 可空列扫 NullInt64、message_seqs 经 UnmarshalSeqClasses 解码）。
func scanKeeperRun(scan func(dest ...any) error) (KeeperRun, error) {
	var r KeeperRun
	var rawSeqs string
	var baseline sql.NullInt64
	err := scan(&r.ID, &r.Project, &r.ColumnCode, &r.Session, &r.Role, &r.EventSeq,
		&r.State, &r.SkippedReason, &r.FailReason, &r.CliSessionID, &r.PID,
		&r.Stdout, &r.Stderr, &rawSeqs, &r.Truncated,
		&r.QueuedAt, &r.StartedAt, &r.FinishedAt, &baseline)
	if err != nil {
		return KeeperRun{}, err
	}
	seqs, err := UnmarshalSeqClasses(rawSeqs)
	if err != nil {
		return KeeperRun{}, err
	}
	r.MessageSeqs = seqs
	if baseline.Valid {
		v := baseline.Int64
		r.BaselineSeq = &v
	}
	return r, nil
}

// keeperRunExistsSQL 幂等查重（UNIQUE 索引承载的键面探测）。
const keeperRunExistsSQL = `SELECT 1 FROM keeper_runs
 WHERE project = ? AND column_code = ? AND session = ? AND role = ? AND event_seq = ?`

// keeperRunInsertSQL 登记落行（state 省略走 DEFAULT 'queued'，queued_at=服务端
// 时钟注入；单一插入形态——skipped 等终态一律经 MarkKeeperRunSkipped 迁移落位，
// 状态机不走登记直写终态的旁路）。
const keeperRunInsertSQL = `INSERT INTO keeper_runs
  (project, column_code, session, role, event_seq, message_seqs, queued_at, baseline_seq)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`

// keeperRunLiveGuard 非终态谓词（终态守卫单源）：UPDATE 命中行必须仍处
// queued/running——终态行 RowsAffected=0 即拒（SQL 层守卫，非读-判-写竞态面）。
const keeperRunLiveGuard = ` AND state IN ('queued','running')`

// b2i 布尔转 truncated 列整型（0/1，CHECK IN (0,1) 相容）。
func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// InsertKeeperRun 登记 queued 回合行（幂等键=坐标四参+event_seq）：重复命中
// 同批事件（该坐标已登记最大 event_seq 相同）返回 ErrKeeperRunDuplicate。
//
// 查重先于插入：单连接池写串行化（MaxOpenConns=1）下 SELECT→INSERT 无进程内
// 竞态，UNIQUE 索引是并发写入者的硬闸兜底；时间序 queued_at=types.NowUTC 注入。
// 坐标为 code 字符串自由形态（ keeper_runs 不设 FK——坐标面由 keeper 配置校验
// 链保证在位，b1-spec R1.3），store 层只做非空与 event_seq 正值兜底。
func (s *Store) InsertKeeperRun(in KeeperRunInput) (KeeperRun, error) {
	if in.Project == "" || in.ColumnCode == "" || in.Session == "" || in.Role == "" {
		return KeeperRun{}, fmt.Errorf("%w: 坐标四参有空值（project/column/session/role 全必填）", ErrKeeperRunInvalid)
	}
	if in.EventSeq <= 0 {
		return KeeperRun{}, fmt.Errorf("%w: event_seq=%d 非法（须为该命中批次最大消息 seq）", ErrKeeperRunInvalid, in.EventSeq)
	}
	seqsJSON, err := MarshalSeqClasses(in.MessageSeqs)
	if err != nil {
		return KeeperRun{}, err
	}
	var exists int
	err = s.DB.QueryRow(keeperRunExistsSQL,
		in.Project, in.ColumnCode, in.Session, in.Role, in.EventSeq).Scan(&exists)
	switch {
	case err == nil:
		return KeeperRun{}, fmt.Errorf("%w: %s/%s/%s/%s event_seq=%d 已登记",
			ErrKeeperRunDuplicate, in.Project, in.ColumnCode, in.Session, in.Role, in.EventSeq)
	case errors.Is(err, sql.ErrNoRows):
		// 未登记，继续插入。
	default:
		return KeeperRun{}, fmt.Errorf("store: 查重 keeper 回合失败: %w", err)
	}
	res, err := s.DB.Exec(keeperRunInsertSQL,
		in.Project, in.ColumnCode, in.Session, in.Role, in.EventSeq, seqsJSON, types.NowUTC(), in.BaselineSeq)
	if err != nil {
		return KeeperRun{}, fmt.Errorf("store: 登记 keeper 回合 %s/%s/%s/%s event_seq=%d 失败: %w",
			in.Project, in.ColumnCode, in.Session, in.Role, in.EventSeq, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return KeeperRun{}, fmt.Errorf("store: 读取 keeper 回合自增 id 失败: %w", err)
	}
	// 回读权威行（state/queued_at 由 DEFAULT/服务端时钟落位，登记方零自证）。
	return s.GetKeeperRunByID(id)
}

// markKeeperRun 带终态守卫的状态迁移执行器：UPDATE RowsAffected=0 时回查区分
// 「行不存在」（ErrKeeperRunNotFound）与「已终态」（ErrKeeperRunTerminal），
// 两态错误均可 errors.Is 判别；被拒迁移零改写（WHERE 守卫，非读-判-写）。
func (s *Store) markKeeperRun(id int64, updateSQL string, args ...any) error {
	res, err := s.DB.Exec(updateSQL, args...)
	if err != nil {
		return fmt.Errorf("store: 迁移 keeper 回合 id=%d 状态失败: %w", id, err)
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		return nil
	}
	var state string
	err = s.DB.QueryRow(`SELECT state FROM keeper_runs WHERE id = ?`, id).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: id=%d", ErrKeeperRunNotFound, id)
	}
	if err != nil {
		return fmt.Errorf("store: 回查 keeper 回合 id=%d 失败: %w", id, err)
	}
	return fmt.Errorf("%w: id=%d state=%s（done/failed/skipped 不可逆）", ErrKeeperRunTerminal, id, state)
}

// MarkKeeperRunRunning 起跑落位（queued→running）：pid=回合进程树根 pid（R5
// 清扫消费，必为正）、started_at=服务端时钟注入。
func (s *Store) MarkKeeperRunRunning(id, pid int64) error {
	if pid <= 0 {
		return fmt.Errorf("%w: pid=%d 非法（running 行必带进程树根 pid）", ErrKeeperRunInvalid, pid)
	}
	return s.markKeeperRun(id,
		`UPDATE keeper_runs SET state = 'running', pid = ?, started_at = ? WHERE id = ?`+keeperRunLiveGuard,
		pid, types.NowUTC(), id)
}

// MarkKeeperRunDone 正常收尾（running/queued→done）：cli_session_id=执行端
// stdout JSON 解析所得（R6 续接消费）+产物落档+截断标志（成功回合也可截断）
// +finished_at=服务端时钟注入。
func (s *Store) MarkKeeperRunDone(id int64, cliSessionID, stdout, stderr string, truncated bool) error {
	return s.markKeeperRun(id,
		`UPDATE keeper_runs SET state = 'done', cli_session_id = ?, stdout = ?, stderr = ?, truncated = ?, finished_at = ?
		 WHERE id = ?`+keeperRunLiveGuard,
		cliSessionID, stdout, stderr, b2i(truncated), types.NowUTC(), id)
}

// MarkKeeperRunFailed 失败收尾（running/queued→failed）：failReason=R5.1 失败
// 分类（超时/非零退出/stdout 空/spawn 失败/cwd 丢失/可执行文件不存在/parse），
// 产物照常落档候裁；spawn 失败形态走 queued→failed（started_at 恒空）。
func (s *Store) MarkKeeperRunFailed(id int64, failReason, stdout, stderr string, truncated bool) error {
	if failReason == "" {
		return fmt.Errorf("%w: fail_reason 必填（state=failed 时非空，DDL CHECK 同闸）", ErrKeeperRunInvalid)
	}
	return s.markKeeperRun(id,
		`UPDATE keeper_runs SET state = 'failed', fail_reason = ?, stdout = ?, stderr = ?, truncated = ?, finished_at = ?
		 WHERE id = ?`+keeperRunLiveGuard,
		failReason, stdout, stderr, b2i(truncated), types.NowUTC(), id)
}

// MarkKeeperRunSkipped 跳过落位（queued/running→skipped 终态）：skippedReason
// 四枚举（recalled/baseline/consumed/ratelimit）；finished_at 记跳过时点，
// 未起跑行 started_at 恒空。
func (s *Store) MarkKeeperRunSkipped(id int64, skippedReason string) error {
	switch skippedReason {
	case KeeperSkippedRecalled, KeeperSkippedBaseline, KeeperSkippedConsumed, KeeperSkippedRatelimit:
	default:
		return fmt.Errorf("%w: skipped_reason=%q 非法（四枚举 recalled/baseline/consumed/ratelimit）", ErrKeeperRunInvalid, skippedReason)
	}
	return s.markKeeperRun(id,
		`UPDATE keeper_runs SET state = 'skipped', skipped_reason = ?, finished_at = ?
		 WHERE id = ?`+keeperRunLiveGuard,
		skippedReason, types.NowUTC(), id)
}

// MaxEventSeqByCoordinate 该坐标已登记最大事件序号（零登记行=0）：重复命中
// 退避判定面——命中事件序号 ≤ 本值即无新消息，不触发新回合（b1-spec R3.6）。
func (s *Store) MaxEventSeqByCoordinate(project, columnCode, session, role string) (int64, error) {
	var maxSeq int64
	err := s.DB.QueryRow(
		`SELECT COALESCE(MAX(event_seq), 0) FROM keeper_runs
		 WHERE project = ? AND column_code = ? AND session = ? AND role = ?`,
		project, columnCode, session, role,
	).Scan(&maxSeq)
	if err != nil {
		return 0, fmt.Errorf("store: 查最大事件序号 %s/%s/%s/%s 失败: %w", project, columnCode, session, role, err)
	}
	return maxSeq, nil
}

// HasAnyRunByCoordinate 该坐标是否已有任意登记行（含终态）：基线取值时点判定
// 面——零登记行时才取新基线（=坐标首次接管语义；keeper 重启不重取，基线经
// baseline_seq 列持久化，b1-spec R4.2/AC4⑤）。
func (s *Store) HasAnyRunByCoordinate(project, columnCode, session, role string) (bool, error) {
	var has int
	err := s.DB.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM keeper_runs
		 WHERE project = ? AND column_code = ? AND session = ? AND role = ?)`,
		project, columnCode, session, role,
	).Scan(&has)
	if err != nil {
		return false, fmt.Errorf("store: 查坐标登记存在性 %s/%s/%s/%s 失败: %w", project, columnCode, session, role, err)
	}
	return has == 1, nil
}

// LatestBaselineByCoordinate 该坐标最近一条非空基线（按落行序取新）：基线跨
// 重启持久化读面（HasAnyRun=true 后由此恢复基线，不重取）。零非空基线返回
// (nil, false, nil)。
func (s *Store) LatestBaselineByCoordinate(project, columnCode, session, role string) (*int64, bool, error) {
	var baseline sql.NullInt64
	err := s.DB.QueryRow(
		`SELECT baseline_seq FROM keeper_runs
		 WHERE project = ? AND column_code = ? AND session = ? AND role = ? AND baseline_seq IS NOT NULL
		 ORDER BY id DESC LIMIT 1`,
		project, columnCode, session, role,
	).Scan(&baseline)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("store: 查坐标基线 %s/%s/%s/%s 失败: %w", project, columnCode, session, role, err)
	}
	v := baseline.Int64
	return &v, true, nil
}

// LatestCliSessionByCoordinate 该坐标最近 done 回合的非空 cli_session_id（R6
// 续接源读面，b1-T6 增量）：cli_session_id 只在回合退出解析 stdout 时落表
// （done 行专属——中断/失败/跳过行恒空或非续接源）；空 id 的 done 行（response
// 独存的 parse 形态）跳过回退取更早 done 的 id。返回 (id, true, nil)；无续接源
// （零 done 历史/全部空 id）=("", false, nil)——调用方按首起回合处理，
// {{CLI_SESSION_ID}} 可选段成对丢弃。
func (s *Store) LatestCliSessionByCoordinate(project, columnCode, session, role string) (string, bool, error) {
	var cliID string
	err := s.DB.QueryRow(
		`SELECT cli_session_id FROM keeper_runs
		 WHERE project = ? AND column_code = ? AND session = ? AND role = ?
		   AND state = 'done' AND cli_session_id != ''
		 ORDER BY id DESC LIMIT 1`,
		project, columnCode, session, role,
	).Scan(&cliID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("store: 查坐标续接源 %s/%s/%s/%s 失败: %w", project, columnCode, session, role, err)
	}
	return cliID, true, nil
}

// CountRunsStartedSince 该坐标最近起跑计数（b1-spec R4.3 频控数据面，b1-T4
// 增量）：started_at >= sinceUTC 且非空的行数——「拉起数」=真实 spawn 过的行，
// pre-start 失败/skipped 行 started_at 恒空不计。started_at 为 ISO8601 UTC
// 秒级文本（types.NowUTC 单一格式），字典序=时间序，直接比较收敛。
func (s *Store) CountRunsStartedSince(project, columnCode, session, role, sinceUTC string) (int, error) {
	var n int
	err := s.DB.QueryRow(
		`SELECT COUNT(*) FROM keeper_runs
		 WHERE project = ? AND column_code = ? AND session = ? AND role = ?
		   AND started_at != '' AND started_at >= ?`,
		project, columnCode, session, role, sinceUTC,
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: 查坐标起跑计数 %s/%s/%s/%s（since=%s）失败: %w",
			project, columnCode, session, role, sinceUTC, err)
	}
	return n, nil
}

// ListRunningRuns 全坐标 running 行清单（按落行序）：启动回收面消费——①按 pid
// 清扫遗留进程树（核身份后杀，R5.4）②running→queued 重排队（基础设施中断续跑
// 语义，非回合自身失败）。
func (s *Store) ListRunningRuns() ([]KeeperRun, error) {
	return s.queryKeeperRuns(
		`SELECT ` + keeperRunSelectColumns + ` FROM keeper_runs WHERE state = 'running' ORDER BY id`)
}

// ListQueuedRunsByCoordinate 该坐标 queued 队列（event_seq 序=队首起跑序）：
// 当前回合退出后按序起跑队首，起跑前置过滤（位点核验/consumed 分类）由 keeper
// 消费本清单后判定（b1-spec R4.3）。
func (s *Store) ListQueuedRunsByCoordinate(project, columnCode, session, role string) ([]KeeperRun, error) {
	return s.queryKeeperRuns(
		`SELECT `+keeperRunSelectColumns+` FROM keeper_runs
		 WHERE project = ? AND column_code = ? AND session = ? AND role = ? AND state = 'queued'
		 ORDER BY event_seq, id`,
		project, columnCode, session, role)
}

// queryKeeperRuns 行集读面聚合器（扫描+解码统一，防各查询散写扫描位序）。
func (s *Store) queryKeeperRuns(query string, args ...any) ([]KeeperRun, error) {
	rows, err := s.DB.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: 查询 keeper 回合失败: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []KeeperRun
	for rows.Next() {
		r, err := scanKeeperRun(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: 扫描 keeper 回合行失败: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: 遍历 keeper 回合行失败: %w", err)
	}
	return out, nil
}

// GetKeeperRunByID 按 id 直读回合行（登记回读与单行断言面）；不存在返回
// ErrKeeperRunNotFound。
func (s *Store) GetKeeperRunByID(id int64) (KeeperRun, error) {
	r, err := scanKeeperRun(s.DB.QueryRow(
		`SELECT `+keeperRunSelectColumns+` FROM keeper_runs WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return KeeperRun{}, fmt.Errorf("%w: id=%d", ErrKeeperRunNotFound, id)
	}
	if err != nil {
		return KeeperRun{}, fmt.Errorf("store: 读 keeper 回合 id=%d 失败: %w", id, err)
	}
	return r, nil
}
