package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"aiteam/internal/types"
)

// ---- b1-T2 keeper 回合登记表测试（b1-spec R2/AC2，M-44）----
// 测试库建法循仓内先例（recall_test.go）：temp 目录+store.Open 建库（WAL 需真文件）；
// 存量库模拟循 TestRecallMigrationUpgradesStockV3 的裸连接手跑迁移停版造法。

// keeperRunColumnsFace keeper_runs 字段面清单（AC2 字段落位：19 列逐名核对）。
var keeperRunColumnsFace = []string{
	"id", "project", "column_code", "session", "role", "event_seq",
	"state", "skipped_reason", "fail_reason", "cli_session_id", "pid",
	"stdout", "stderr", "message_seqs", "truncated",
	"queued_at", "started_at", "finished_at", "baseline_seq",
}

// insertQueuedRun 登记一行 queued 夹具（免重复样板；非直插 SQL——走被测的
// InsertKeeperRun 生产路径，与 recall_test.go 直插夹具不同：本表无 FK 依赖链，
// 直插反而绕开幂等键被测面）。
func insertQueuedRun(t *testing.T, s *Store, project, col, session, role string, eventSeq int64, seqs []SeqClass, baseline *int64) KeeperRun {
	t.Helper()
	r, err := s.InsertKeeperRun(KeeperRunInput{
		Project: project, ColumnCode: col, Session: session, Role: role,
		EventSeq: eventSeq, MessageSeqs: seqs, BaselineSeq: baseline,
	})
	if err != nil {
		t.Fatalf("InsertKeeperRun(%s/%s/%s/%s event_seq=%d) 失败: %v", project, col, session, role, eventSeq, err)
	}
	return r
}

// keeperRunRow 直查 keeper_runs 单行（断言用权威证据源——不依赖被测方法返回面
// 自证，形态同 recall_test.go tombstoneRow；扫描器与生产读路径共用 scanKeeperRun，
// 直查的价值在 SQL 列清单与库内真值，不在扫描器复算）。
func keeperRunRow(t *testing.T, s *Store, id int64) (KeeperRun, bool) {
	t.Helper()
	r, err := scanKeeperRun(s.DB.QueryRow(
		`SELECT `+keeperRunSelectColumns+` FROM keeper_runs WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return KeeperRun{}, false
	}
	if err != nil {
		t.Fatalf("直查 keeper_runs id=%d 失败: %v", id, err)
	}
	return r, true
}

// keeperRunTableColumns 读 keeper_runs 列名集合（PRAGMA table_info）。
func keeperRunTableColumns(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(keeper_runs)`)
	if err != nil {
		t.Fatalf("查询 table_info(keeper_runs) 失败: %v", err)
	}
	defer func() { _ = rows.Close() }()
	cols := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("扫描 table_info 行失败: %v", err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历 table_info 失败: %v", err)
	}
	return cols
}

// terminalReject 断言终态行的四种迁移全部被拒（ErrKeeperRunTerminal 可判别，
// 覆盖迟到回执形态）。skipReason/failReason 取合法枚举值——错误必须来自终态
// 守卫而非入参校验。
func terminalReject(t *testing.T, s *Store, id int64) {
	t.Helper()
	for name, fn := range map[string]func() error{
		"running": func() error { return s.MarkKeeperRunRunning(id, 99) },
		"done":    func() error { return s.MarkKeeperRunDone(id, "cli-late", "o", "e", false) },
		"failed":  func() error { return s.MarkKeeperRunFailed(id, "timeout", "", "", false) },
		"skipped": func() error { return s.MarkKeeperRunSkipped(id, KeeperSkippedConsumed) },
	} {
		if err := fn(); !errors.Is(err, ErrKeeperRunTerminal) {
			t.Errorf("终态行 %s 迁移 err = %v，期望 errors.Is ErrKeeperRunTerminal（终态不可逆，含迟到回执）", name, err)
		}
	}
}

// TestKeeperRunMigrationNewDBDirect 新库直建全表（AC2 迁移面之一）：Open 建
// keeper_runs、user_version=迁移数组末位、19 列字段面逐名在位无多余列。
func TestKeeperRunMigrationNewDBDirect(t *testing.T) {
	s := openTemp(t)

	tables := masterNames(t, s.DB, "table")
	if !tables["keeper_runs"] {
		t.Fatal("新库缺 keeper_runs 表（迁移 v5 未生效）")
	}
	if v := userVersion(t, s.DB); v != len(migrations) {
		t.Errorf("user_version = %d，期望 = 迁移数组长度 %d", v, len(migrations))
	}
	cols := keeperRunTableColumns(t, s.DB)
	for _, name := range keeperRunColumnsFace {
		if !cols[name] {
			t.Errorf("keeper_runs 缺列 %q（字段面残缺）", name)
		}
	}
	if len(cols) != len(keeperRunColumnsFace) {
		t.Errorf("keeper_runs 列数 = %d，期望 %d（多余列: %v）", len(cols), len(keeperRunColumnsFace), cols)
	}
}

// TestKeeperRunMigrationUpgradesStockV4 存量库升级路径（AC2：存量库模拟+user_version
// 断言）：裸连接手跑迁移 v1~v4 停版（user_version=4，含 v4 墓碑存量行），关闭后
// store.Open 重开——v5 自动补 keeper_runs 表、存量行零扰动、升级库上登记可用；
// 二次重开幂等（版本不动、表与行均在）。造法循 TestRecallMigrationUpgradesStockV3。
func TestKeeperRunMigrationUpgradesStockV4(t *testing.T) {
	v4Path := filepath.Join(t.TempDir(), "stock-v4.db")
	db, err := sql.Open("sqlite", "file:"+v4Path)
	if err != nil {
		t.Fatalf("裸开存量 v4 库失败: %v", err)
	}
	for _, m := range migrations[:4] { // v1 基线 + v2 + v3 + v4，止步于 4
		if _, err := db.Exec(m.sql); err != nil {
			t.Fatalf("手跑迁移 v%d 失败: %v", m.version, err)
		}
	}
	if _, err := db.Exec(`PRAGMA user_version=4`); err != nil {
		t.Fatalf("停版 user_version=4 失败: %v", err)
	}
	// 裸连接未开 foreign_keys，直插 v4 墓碑存量行免 messages 父行（先例同
	// TestRecallMigrationUpgradesStockV3）——升级不得扰动存量域。
	if _, err := db.Exec(`INSERT INTO recalled_messages (message_seq, recalled_by_session, reason, created_at)
		VALUES (1, 7, 'v4 时代存量墓碑', '2026-12-01T00:00:00Z')`); err != nil {
		t.Fatalf("插入 v4 时代存量墓碑失败: %v", err)
	}
	if _, found := keeperRunTableColumns(t, db)["id"]; found {
		t.Fatal("存量 v4 库不该已有 keeper_runs 表（造库失误）")
	}
	if err := db.Close(); err != nil {
		t.Fatalf("关闭存量 v4 库失败: %v", err)
	}

	// 重开：v5 自动补表，版本追至迁移数组末位；存量域零扰动。
	s, err := Open(v4Path)
	if err != nil {
		t.Fatalf("存量 v4 库重开失败: %v", err)
	}
	if v := userVersion(t, s.DB); v != len(migrations) {
		t.Errorf("存量 v4 库重开后 user_version = %d，期望 = %d（v5 补表）", v, len(migrations))
	}
	if _, found := tombstoneRow(t, s, 1); !found {
		t.Error("升级后 v4 墓碑存量行丢失——存量域被扰动")
	}
	// 升级库上登记面可用：插入+回读+幂等拒绝全链。
	r := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 5, nil, nil)
	if r.ID <= 0 || r.State != KeeperRunQueued {
		t.Fatalf("升级库登记行 = (id=%d state=%q)，期望 id>0 queued", r.ID, r.State)
	}
	if _, err := s.InsertKeeperRun(KeeperRunInput{Project: "p-a", ColumnCode: "01",
		Session: "executor-A", Role: "executor", EventSeq: 5}); !errors.Is(err, ErrKeeperRunDuplicate) {
		t.Errorf("升级库幂等拒绝 err = %v，期望 ErrKeeperRunDuplicate", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("升级库 Close 失败: %v", err)
	}

	// 二次重开幂等：版本不动、登记行仍在。
	s2, err := Open(v4Path)
	if err != nil {
		t.Fatalf("二次重开失败: %v", err)
	}
	defer func() { _ = s2.Close() }()
	if v := userVersion(t, s2.DB); v != len(migrations) {
		t.Errorf("二次重开后 user_version = %d，期望 %d（幂等）", v, len(migrations))
	}
	if got, found := keeperRunRow(t, s2, r.ID); !found || got.EventSeq != 5 {
		t.Errorf("二次重开后登记行 = (%+v, found=%v)，期望 event_seq=5 行在位", got, found)
	}
}

// TestKeeperRunDDLCheckBackstop DB 层 CHECK 兜底硬闸（store 层入参校验被绕开时
// 的最后防线——keeper 直开库写本表，DDL 闸与代码闸双保险）：skipped 缺分类、
// failed 缺失败原因、枚举外 state 三形态直写均被拒。
func TestKeeperRunDDLCheckBackstop(t *testing.T) {
	s := openTemp(t)
	r := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 1, nil, nil)

	if _, err := s.DB.Exec(`UPDATE keeper_runs SET state='skipped', skipped_reason='' WHERE id=?`, r.ID); err == nil {
		t.Error("skipped+空 skipped_reason 直写未被 DB CHECK 拒")
	}
	if _, err := s.DB.Exec(`UPDATE keeper_runs SET state='failed' WHERE id=?`, r.ID); err == nil {
		t.Error("failed+空 fail_reason 直写未被 DB CHECK 拒")
	}
	if _, err := s.DB.Exec(`UPDATE keeper_runs SET state='canceled' WHERE id=?`, r.ID); err == nil {
		t.Error("枚举外 state 直写未被 DB CHECK 拒")
	}
}

// TestKeeperRunInsertIdempotencyKey 幂等键防重（AC2：坐标四参+event_seq，UNIQUE
// 承载）：同坐标同 event_seq 二次登记被拒（errors.Is 判别）且不落行；不同坐标
// 同 event_seq 可并存；同坐标不同 event_seq 可并存；入参校验（坐标空值/event_seq
// 非正）拒绝登记。
func TestKeeperRunInsertIdempotencyKey(t *testing.T) {
	s := openTemp(t)

	r1 := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 5, nil, nil)
	if _, err := s.InsertKeeperRun(KeeperRunInput{Project: "p-a", ColumnCode: "01",
		Session: "executor-A", Role: "executor", EventSeq: 5}); !errors.Is(err, ErrKeeperRunDuplicate) {
		t.Fatalf("同坐标同 event_seq 二次登记 err = %v，期望 errors.Is ErrKeeperRunDuplicate", err)
	}
	if n := countRows(t, s, "keeper_runs"); n != 1 {
		t.Fatalf("重复登记后行数 = %d，期望仍 1（拒绝即零落行）", n)
	}

	// 不同坐标（会话不同）同 event_seq：可并存。
	r2 := insertQueuedRun(t, s, "p-a", "01", "executor-B", "executor", 5, nil, nil)
	// 同坐标不同 event_seq：可并存。
	r3 := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 6, nil, nil)
	if r1.ID == r2.ID || r1.ID == r3.ID || r2.ID == r3.ID {
		t.Fatalf("并存行 id 冲突: %d/%d/%d", r1.ID, r2.ID, r3.ID)
	}
	if n := countRows(t, s, "keeper_runs"); n != 3 {
		t.Fatalf("并存登记后行数 = %d，期望 3", n)
	}

	// 入参校验：坐标四参空值 / event_seq 非正 → ErrKeeperRunInvalid 零落行。
	if _, err := s.InsertKeeperRun(KeeperRunInput{Project: "", ColumnCode: "01",
		Session: "executor-A", Role: "executor", EventSeq: 7}); !errors.Is(err, ErrKeeperRunInvalid) {
		t.Errorf("空 project 登记 err = %v，期望 ErrKeeperRunInvalid", err)
	}
	if _, err := s.InsertKeeperRun(KeeperRunInput{Project: "p-a", ColumnCode: "01",
		Session: "executor-A", Role: "executor", EventSeq: 0}); !errors.Is(err, ErrKeeperRunInvalid) {
		t.Errorf("event_seq=0 登记 err = %v，期望 ErrKeeperRunInvalid（事件序号=命中批次最大消息 seq，必为正）", err)
	}
	if n := countRows(t, s, "keeper_runs"); n != 3 {
		t.Errorf("非法入参后行数 = %d，期望仍 3（拒绝即零落行）", n)
	}
}

// TestKeeperRunStatePathsAndTerminalGuard 五态迁移合法路径全覆盖+终态不可逆
// （AC2 核心）：done/failed/skipped 行的每种再迁移（含迟到回执）都被拒且
// RowsAffected=0 零改写；入参校验与 NotFound 可判别。
func TestKeeperRunStatePathsAndTerminalGuard(t *testing.T) {
	const t0 = "2026-12-11T08:00:00Z"
	const t1 = "2026-12-11T09:00:00Z"
	injectFixedClock(t, t0)
	s := openTemp(t)

	// ---- 合法路径 1：queued→running→done（正常回合全链）----
	done := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 5, nil, nil)
	if done.ID <= 0 || done.State != KeeperRunQueued || done.QueuedAt != t0 {
		t.Fatalf("登记行 = (id=%d state=%q queued_at=%q)，期望 id>0 queued/%s", done.ID, done.State, done.QueuedAt, t0)
	}
	if err := s.MarkKeeperRunRunning(done.ID, 1001); err != nil {
		t.Fatalf("queued→running 失败: %v", err)
	}
	if got, _ := keeperRunRow(t, s, done.ID); got.State != KeeperRunRunning || got.PID != 1001 || got.StartedAt != t0 {
		t.Fatalf("running 行 = (state=%q pid=%d started_at=%q)，期望 (running, 1001, %s)", got.State, got.PID, got.StartedAt, t0)
	}
	types.NowUTC = func() string { return t1 }
	if err := s.MarkKeeperRunDone(done.ID, "cli-sess-1", "out", "err", true); err != nil {
		t.Fatalf("running→done 失败: %v", err)
	}
	gotDone, _ := keeperRunRow(t, s, done.ID)
	if gotDone.State != KeeperRunDone || gotDone.CliSessionID != "cli-sess-1" ||
		gotDone.FinishedAt != t1 || gotDone.StartedAt != t0 || gotDone.PID != 1001 {
		t.Fatalf("done 行漂移：(state=%q cli=%q finished=%q started=%q pid=%d)，期望起点/归属字段不被终态改写",
			gotDone.State, gotDone.CliSessionID, gotDone.FinishedAt, gotDone.StartedAt, gotDone.PID)
	}
	// 迟到回执拒绝（AC2 单列）：done 行二次 MarkKeeperRunDone 被拒。
	if err := s.MarkKeeperRunDone(done.ID, "cli-late", "", "", false); !errors.Is(err, ErrKeeperRunTerminal) {
		t.Fatalf("done 行迟到回执 err = %v，期望 errors.Is ErrKeeperRunTerminal", err)
	}
	if got, _ := keeperRunRow(t, s, done.ID); got.CliSessionID != "cli-sess-1" {
		t.Fatalf("被拒的迟到回执改写了 cli_session_id = %q，期望仍 %q（RowsAffected=0 零改写）", got.CliSessionID, "cli-sess-1")
	}

	// ---- 合法路径 2：queued→running→failed（超时/非零退出/stdout 空/parse 形态）----
	injectFixedClock(t, t0) // 时钟复位对齐夹具（done 段已推进到 t1）
	failed := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 6, nil, nil)
	if err := s.MarkKeeperRunRunning(failed.ID, 1002); err != nil {
		t.Fatalf("夹具起跑失败: %v", err)
	}
	types.NowUTC = func() string { return t1 }
	if err := s.MarkKeeperRunFailed(failed.ID, "timeout", "partial-stdout", "kill-stderr", false); err != nil {
		t.Fatalf("running→failed 失败: %v", err)
	}
	if got, _ := keeperRunRow(t, s, failed.ID); got.State != KeeperRunFailed || got.FailReason != "timeout" || got.StartedAt != t0 || got.FinishedAt != t1 {
		t.Fatalf("failed 行漂移：(state=%q reason=%q started=%q finished=%q)", got.State, got.FailReason, got.StartedAt, got.FinishedAt)
	}

	// ---- 合法路径 3：queued→failed（spawn 失败形态：未起跑，started_at 恒空）----
	injectFixedClock(t, t0) // 时钟复位对齐夹具
	spawnFail := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 7, nil, nil)
	if err := s.MarkKeeperRunFailed(spawnFail.ID, "spawn 失败: cwd 不存在", "", "", false); err != nil {
		t.Fatalf("queued→failed 失败: %v", err)
	}
	if got, _ := keeperRunRow(t, s, spawnFail.ID); got.State != KeeperRunFailed || got.StartedAt != "" || got.FinishedAt != t0 || got.PID != 0 {
		t.Fatalf("queued→failed 行 = (state=%q started=%q finished=%q pid=%d)，期望未起跑形态 (started 空, %s, 0)",
			got.State, got.StartedAt, got.FinishedAt, got.PID, t0)
	}

	// ---- 合法路径 4：queued→skipped（四分类枚举逐一落位）----
	injectFixedClock(t, t0) // 时钟复位对齐夹具
	for i, reason := range []string{KeeperSkippedRecalled, KeeperSkippedBaseline, KeeperSkippedConsumed, KeeperSkippedRatelimit} {
		r := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", int64(10+i), nil, nil)
		if err := s.MarkKeeperRunSkipped(r.ID, reason); err != nil {
			t.Fatalf("queued→skipped(%s) 失败: %v", reason, err)
		}
		got, _ := keeperRunRow(t, s, r.ID)
		if got.State != KeeperRunSkipped || got.SkippedReason != reason || got.StartedAt != "" || got.FinishedAt != t0 {
			t.Fatalf("skipped(%s) 行 = (state=%q reason=%q started=%q finished=%q)，期望 (skipped, %s, 空, %s)",
				reason, got.State, got.SkippedReason, got.StartedAt, got.FinishedAt, reason, t0)
		}
	}

	// ---- 终态不可逆：done/failed/skipped 三行各做四迁移全拒（含迟到回执）----
	terminalReject(t, s, done.ID)
	terminalReject(t, s, failed.ID)
	skippedRow := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 99, nil, nil)
	if err := s.MarkKeeperRunSkipped(skippedRow.ID, KeeperSkippedRatelimit); err != nil {
		t.Fatalf("夹具跳过失败: %v", err)
	}
	terminalReject(t, s, skippedRow.ID)

	// ---- 入参校验（迁移前拒绝，零 SQL 副作用）----
	running := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 100, nil, nil)
	if err := s.MarkKeeperRunRunning(running.ID, 0); !errors.Is(err, ErrKeeperRunInvalid) {
		t.Errorf("pid=0 起跑 err = %v，期望 ErrKeeperRunInvalid（running 行必带进程树根 pid）", err)
	}
	if err := s.MarkKeeperRunFailed(running.ID, "", "", "", false); !errors.Is(err, ErrKeeperRunInvalid) {
		t.Errorf("fail_reason 空 err = %v，期望 ErrKeeperRunInvalid", err)
	}
	if err := s.MarkKeeperRunSkipped(running.ID, "bogus"); !errors.Is(err, ErrKeeperRunInvalid) {
		t.Errorf("skipped_reason 枚举外 err = %v，期望 ErrKeeperRunInvalid", err)
	}
	if got, _ := keeperRunRow(t, s, running.ID); got.State != KeeperRunQueued {
		t.Errorf("被拒迁移改写了 state = %q，期望仍 queued", got.State)
	}

	// ---- NotFound：不存在的 id 可判别 ----
	if err := s.MarkKeeperRunRunning(99999, 1); !errors.Is(err, ErrKeeperRunNotFound) {
		t.Errorf("不存在 id 起跑 err = %v，期望 ErrKeeperRunNotFound", err)
	}
	if err := s.MarkKeeperRunDone(99999, "", "", "", false); !errors.Is(err, ErrKeeperRunNotFound) {
		t.Errorf("不存在 id 收尾 err = %v，期望 ErrKeeperRunNotFound", err)
	}
	if _, err := s.GetKeeperRunByID(99999); !errors.Is(err, ErrKeeperRunNotFound) {
		t.Errorf("不存在 id 查询 err = %v，期望 ErrKeeperRunNotFound", err)
	}
}

// TestKeeperRunFieldRoundTrip CRUD 字段落位（AC2：cli_session_id/pid/stdout/stderr/
// 事件序号/批内 seq 清单/skipped 分类/truncated 全字段写入读出逐字段断言）：
// done 全字段链 + baseline_seq 两态（指针落列/nil）+ GetKeeperRunByID 与直查同源。
func TestKeeperRunFieldRoundTrip(t *testing.T) {
	const t0 = "2026-12-11T08:00:00Z"
	const t1 = "2026-12-11T09:30:00Z"
	const t2 = "2026-12-11T11:00:00Z"
	injectFixedClock(t, t0)
	s := openTemp(t)
	baseline := int64(42)
	mixed := []SeqClass{
		{Seq: 5, Class: SeqClassRecalled},
		{Seq: 6, Class: SeqClassBaseline},
		{Seq: 7, Class: SeqClassRunnable},
	}

	// done 全字段：混合批登记（基线显式落列）→running→done。
	r := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 7, mixed, &baseline)
	if err := s.MarkKeeperRunRunning(r.ID, 4321); err != nil {
		t.Fatalf("起跑失败: %v", err)
	}
	types.NowUTC = func() string { return t1 }
	if err := s.MarkKeeperRunDone(r.ID, "cli-sess-abc", "stdout 全文", "stderr 全文", true); err != nil {
		t.Fatalf("收尾失败: %v", err)
	}
	got, found := keeperRunRow(t, s, r.ID)
	if !found {
		t.Fatal("直查 done 行丢失")
	}
	if got.ID != r.ID || got.Project != "p-a" || got.ColumnCode != "01" ||
		got.Session != "executor-A" || got.Role != "executor" || got.EventSeq != 7 {
		t.Errorf("坐标/事件序号漂移: %+v", got)
	}
	if got.State != KeeperRunDone {
		t.Errorf("State = %q，期望 done", got.State)
	}
	if got.SkippedReason != "" || got.FailReason != "" {
		t.Errorf("非对应原因列残留: skipped_reason=%q fail_reason=%q，期望全空", got.SkippedReason, got.FailReason)
	}
	if got.CliSessionID != "cli-sess-abc" {
		t.Errorf("CliSessionID = %q，期望 cli-sess-abc（R6 续接消费）", got.CliSessionID)
	}
	if got.PID != 4321 {
		t.Errorf("PID = %d，期望 4321（R5 清扫消费）", got.PID)
	}
	if got.Stdout != "stdout 全文" || got.Stderr != "stderr 全文" {
		t.Errorf("落档漂移: stdout=%q stderr=%q", got.Stdout, got.Stderr)
	}
	if !got.Truncated {
		t.Error("Truncated = false，期望 true（截断独立标志列，成功回合也可截断）")
	}
	if got.QueuedAt != t0 || got.StartedAt != t0 || got.FinishedAt != t1 {
		t.Errorf("时间序漂移: queued=%q started=%q finished=%q，期望 %s/%s/%s", got.QueuedAt, got.StartedAt, got.FinishedAt, t0, t0, t1)
	}
	if got.BaselineSeq == nil || *got.BaselineSeq != baseline {
		t.Errorf("BaselineSeq = %v，期望 &%d（基线显式落列）", got.BaselineSeq, baseline)
	}
	if len(got.MessageSeqs) != 3 {
		t.Fatalf("MessageSeqs = %v，期望 3 元素混合批", got.MessageSeqs)
	}

	// GetKeeperRunByID 与直查同源（读路径生产入口）。
	byGetter, err := s.GetKeeperRunByID(r.ID)
	if err != nil {
		t.Fatalf("GetKeeperRunByID 失败: %v", err)
	}
	if byGetter.CliSessionID != got.CliSessionID || byGetter.PID != got.PID ||
		byGetter.Truncated != got.Truncated || !slices.Equal(byGetter.MessageSeqs, got.MessageSeqs) {
		t.Errorf("GetKeeperRunByID 与直查不同源: %+v vs %+v", byGetter, got)
	}

	// baseline_seq=nil 态：读回 nil（可空列两态之二）。
	plain := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 8, nil, nil)
	if gotPlain, _ := keeperRunRow(t, s, plain.ID); gotPlain.BaselineSeq != nil {
		t.Errorf("未传基线读回 = %v，期望 nil", gotPlain.BaselineSeq)
	}
}

// TestKeeperRunMessageSeqsJSON 混合批一条事件行落位（AC2：批内逐消息分类标注
// 读写往返一致）+ MarshalSeqClasses/UnmarshalSeqClasses helper 单测（含空清单、
// 非法 JSON、往返一致）。
func TestKeeperRunMessageSeqsJSON(t *testing.T) {
	s := openTemp(t)

	// helper 往返：序列化→反序列化深等。
	mixed := []SeqClass{
		{Seq: 5, Class: "recalled"},
		{Seq: 6, Class: "baseline"},
		{Seq: 7, Class: "runnable"},
	}
	raw, err := MarshalSeqClasses(mixed)
	if err != nil {
		t.Fatalf("MarshalSeqClasses 失败: %v", err)
	}
	if raw != `[{"seq":5,"class":"recalled"},{"seq":6,"class":"baseline"},{"seq":7,"class":"runnable"}]` {
		t.Errorf("MarshalSeqClasses = %s，期望 spec R2.4 形态逐字", raw)
	}
	back, err := UnmarshalSeqClasses(raw)
	if err != nil {
		t.Fatalf("UnmarshalSeqClasses 失败: %v", err)
	}
	if !slices.Equal(back, mixed) {
		t.Errorf("往返不一致: %v，期望 %v", back, mixed)
	}
	// 空清单：nil 与空切片同归 "[]"（防 json.Marshal(nil) 落 "null"）。
	for name, seqs := range map[string][]SeqClass{"nil": nil, "空切片": {}} {
		got, err := MarshalSeqClasses(seqs)
		if err != nil || got != "[]" {
			t.Errorf("MarshalSeqClasses(%s) = (%q, %v)，期望 (\"[]\", nil)", name, got, err)
		}
	}
	if empty, err := UnmarshalSeqClasses("[]"); err != nil || len(empty) != 0 {
		t.Errorf("UnmarshalSeqClasses(\"[]\") = (%v, %v)，期望零元素无错", empty, err)
	}
	if empty, err := UnmarshalSeqClasses(""); err != nil || len(empty) != 0 {
		t.Errorf("UnmarshalSeqClasses(\"\") = (%v, %v)，期望零元素无错（存量缺省空串兼容）", empty, err)
	}
	if _, err := UnmarshalSeqClasses("{not-json"); err == nil {
		t.Error("非法 JSON 未报错")
	}

	// 混合批落库往返：一条事件行，批内逐消息标分类读回一致。
	r := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 7, mixed, nil)
	got, _ := keeperRunRow(t, s, r.ID)
	if !slices.Equal(got.MessageSeqs, mixed) {
		t.Errorf("落库往返 MessageSeqs = %v，期望 %v（混合批一条事件行、逐消息分类不丢）", got.MessageSeqs, mixed)
	}
	if n := countRows(t, s, "keeper_runs"); n != 1 {
		t.Errorf("混合批行数 = %d，期望 1（不按消息拆多行）", n)
	}

	// 缺省：不带批内清单登记 → 读回零元素（DEFAULT '[]'）。
	plain := insertQueuedRun(t, s, "p-a", "01", "executor-A", "executor", 8, nil, nil)
	if gotPlain, _ := keeperRunRow(t, s, plain.ID); len(gotPlain.MessageSeqs) != 0 {
		t.Errorf("缺省 MessageSeqs = %v，期望零元素", gotPlain.MessageSeqs)
	}
}

// TestKeeperRunQueryHelpers 查询辅助面（T3/T4/T5 消费形态）：MaxEventSeqByCoordinate
// （重复命中退避判定）/HasAnyRunByCoordinate（基线取值时点）/LatestBaselineByCoordinate
// （基线跨重启持久化）/ListQueuedRunsByCoordinate（队首起跑序）/ListRunningRuns
// （启动清扫）。各查询按坐标隔离、按状态过滤、按序返回。
func TestKeeperRunQueryHelpers(t *testing.T) {
	s := openTemp(t)
	const (
		coord = "p-a"
		col   = "01"
		sess  = "executor-A"
		role  = "executor"
	)

	// 零登记行：空态全貌（Max=0/HasAny=false/基线未取/队列空/在途空）。
	if maxSeq, err := s.MaxEventSeqByCoordinate(coord, col, sess, role); err != nil || maxSeq != 0 {
		t.Errorf("空坐标 MaxEventSeq = (%d, %v)，期望 (0, nil)", maxSeq, err)
	}
	if has, err := s.HasAnyRunByCoordinate(coord, col, sess, role); err != nil || has {
		t.Errorf("空坐标 HasAnyRun = (%v, %v)，期望 (false, nil)", has, err)
	}
	if b, found, err := s.LatestBaselineByCoordinate(coord, col, sess, role); err != nil || found || b != nil {
		t.Errorf("空坐标 LatestBaseline = (%v, %v, %v)，期望 (nil, false, nil)", b, found, err)
	}
	if runs, err := s.ListQueuedRunsByCoordinate(coord, col, sess, role); err != nil || len(runs) != 0 {
		t.Errorf("空坐标 ListQueued = (%d 行, %v)，期望 (0, nil)", len(runs), err)
	}
	if runs, err := s.ListRunningRuns(); err != nil || len(runs) != 0 {
		t.Errorf("空库 ListRunningRuns = (%d 行, %v)，期望 (0, nil)", len(runs), err)
	}

	// 坐标 A 两行（基线落列一显式一缺省）+ 坐标 B 同 seq 并存一行。
	b3 := int64(3)
	r5 := insertQueuedRun(t, s, coord, col, sess, role, 5, nil, &b3)
	r9 := insertQueuedRun(t, s, coord, col, sess, role, 9, nil, nil)
	insertQueuedRun(t, s, coord, col, "executor-B", role, 5, nil, nil) // B 坐标（隔离对照）

	if maxSeq, err := s.MaxEventSeqByCoordinate(coord, col, sess, role); err != nil || maxSeq != 9 {
		t.Errorf("坐标 A MaxEventSeq = (%d, %v)，期望 (9, nil)", maxSeq, err)
	}
	if has, err := s.HasAnyRunByCoordinate(coord, col, sess, role); err != nil || !has {
		t.Errorf("坐标 A HasAnyRun = (%v, %v)，期望 (true, nil)", has, err)
	}
	if has, err := s.HasAnyRunByCoordinate("none", "x", "y", "z"); err != nil || has {
		t.Errorf("他坐标 HasAnyRun = (%v, %v)，期望 (false, nil)", has, err)
	}
	// 基线跨行取值：最新一条非空基线（r9 缺省，取 r5 的 3）。
	if b, found, err := s.LatestBaselineByCoordinate(coord, col, sess, role); err != nil || !found || b == nil || *b != b3 {
		t.Errorf("坐标 A LatestBaseline = (%v, %v, %v)，期望 (&3, true, nil)", b, found, err)
	}

	// 队列序与状态过滤：A 队列=[5,9]（event_seq 序）；B 不混入。
	queued, err := s.ListQueuedRunsByCoordinate(coord, col, sess, role)
	if err != nil {
		t.Fatalf("ListQueuedRunsByCoordinate 失败: %v", err)
	}
	if len(queued) != 2 || queued[0].ID != r5.ID || queued[1].ID != r9.ID {
		t.Fatalf("A 队列 = %v，期望 [%d %d]（event_seq 序）", queued, r5.ID, r9.ID)
	}
	// 起跑 r5 后：队列只剩 r9；ListRunningRuns 含 r5（跨坐标在途扫描）。
	if err := s.MarkKeeperRunRunning(r5.ID, 777); err != nil {
		t.Fatalf("起跑失败: %v", err)
	}
	if queued, err = s.ListQueuedRunsByCoordinate(coord, col, sess, role); err != nil || len(queued) != 1 || queued[0].ID != r9.ID {
		t.Fatalf("起跑后 A 队列 = %v，期望仅 [%d]", queued, r9.ID)
	}
	running, err := s.ListRunningRuns()
	if err != nil {
		t.Fatalf("ListRunningRuns 失败: %v", err)
	}
	if len(running) != 1 || running[0].ID != r5.ID || running[0].PID != 777 {
		t.Fatalf("在途清单 = %v，期望仅 id=%d（pid=777）", running, r5.ID)
	}
	// 终态化后：在途清单清空（清扫面只看 running）。
	if err := s.MarkKeeperRunDone(r5.ID, "cli-x", "", "", false); err != nil {
		t.Fatalf("收尾失败: %v", err)
	}
	if running, err = s.ListRunningRuns(); err != nil || len(running) != 0 {
		t.Errorf("终态化后在途清单 = (%v, %v)，期望空", running, err)
	}
}

// TestLatestCliSessionByCoordinate 续接源查询（b1-T6 增量，R6/AC9）：最近 done
// 回合的非空 cli_session_id——空态/非 done 行不计（running/failed/skipped 行非
// 续接源）/空 id 的 done 行跳过回退取更早 done/多 done 取最新/他坐标隔离。
func TestLatestCliSessionByCoordinate(t *testing.T) {
	s := openTemp(t)
	const (
		coord = "p-a"
		col   = "01"
		sess  = "executor-A"
		role  = "executor"
	)

	// 空态：零登记行=无续接源。
	if id, found, err := s.LatestCliSessionByCoordinate(coord, col, sess, role); err != nil || found || id != "" {
		t.Fatalf("空坐标 LatestCliSession = (%q, %v, %v)，期望 (%q, false, nil)", id, found, err, "")
	}

	// done 行落 id → 取到。
	r1 := insertQueuedRun(t, s, coord, col, sess, role, 2, nil, nil)
	if err := s.MarkKeeperRunRunning(r1.ID, 101); err != nil {
		t.Fatalf("起跑失败: %v", err)
	}
	if err := s.MarkKeeperRunDone(r1.ID, "cli-session-a", "{}", "", false); err != nil {
		t.Fatalf("done 迁移失败: %v", err)
	}
	if id, found, err := s.LatestCliSessionByCoordinate(coord, col, sess, role); err != nil || !found || id != "cli-session-a" {
		t.Fatalf("done 行后 LatestCliSession = (%q, %v, %v)，期望 (%q, true, nil)", id, found, err, "cli-session-a")
	}

	// running 在途行（非 done，列空）不改变取值。
	r2 := insertQueuedRun(t, s, coord, col, sess, role, 3, nil, nil)
	if err := s.MarkKeeperRunRunning(r2.ID, 102); err != nil {
		t.Fatalf("起跑失败: %v", err)
	}
	if id, found, err := s.LatestCliSessionByCoordinate(coord, col, sess, role); err != nil || !found || id != "cli-session-a" {
		t.Fatalf("running 在途 LatestCliSession = (%q, %v, %v)，期望仍取 r1 (%q, true, nil)", id, found, err, "cli-session-a")
	}

	// 空 id 的 done 行跳过：r2 done 但 cli_session_id 空（response 独存 parse
	// 形态）→ 回退取 r1 的 id。
	if err := s.MarkKeeperRunDone(r2.ID, "", `{"response":"only"}`, "", false); err != nil {
		t.Fatalf("done 迁移失败: %v", err)
	}
	if id, found, err := s.LatestCliSessionByCoordinate(coord, col, sess, role); err != nil || !found || id != "cli-session-a" {
		t.Fatalf("空 id done 行应跳过取更早: (%q, %v, %v)，期望 (%q, true, nil)", id, found, err, "cli-session-a")
	}

	// 多 done 取最新（按落行序）。
	r3 := insertQueuedRun(t, s, coord, col, sess, role, 4, nil, nil)
	if err := s.MarkKeeperRunRunning(r3.ID, 103); err != nil {
		t.Fatalf("起跑失败: %v", err)
	}
	if err := s.MarkKeeperRunDone(r3.ID, "cli-session-c", "{}", "", false); err != nil {
		t.Fatalf("done 迁移失败: %v", err)
	}
	if id, found, err := s.LatestCliSessionByCoordinate(coord, col, sess, role); err != nil || !found || id != "cli-session-c" {
		t.Fatalf("多 done 应取最新: (%q, %v, %v)，期望 (%q, true, nil)", id, found, err, "cli-session-c")
	}

	// 坐标隔离：B 坐标零登记。
	if id, found, err := s.LatestCliSessionByCoordinate("p-b", col, sess, role); err != nil || found || id != "" {
		t.Fatalf("他坐标 LatestCliSession = (%q, %v, %v)，期望 (%q, false, nil)", id, found, err, "")
	}

	// failed 行不算源：r4 失败收尾后仍取 r3 的 id。
	r4 := insertQueuedRun(t, s, coord, col, sess, role, 5, nil, nil)
	if err := s.MarkKeeperRunRunning(r4.ID, 104); err != nil {
		t.Fatalf("起跑失败: %v", err)
	}
	if err := s.MarkKeeperRunFailed(r4.ID, "超时", "", "", false); err != nil {
		t.Fatalf("failed 迁移失败: %v", err)
	}
	if id, found, err := s.LatestCliSessionByCoordinate(coord, col, sess, role); err != nil || !found || id != "cli-session-c" {
		t.Fatalf("failed 行后 LatestCliSession = (%q, %v, %v)，期望仍取最新 done (%q, true, nil)", id, found, err, "cli-session-c")
	}
}
