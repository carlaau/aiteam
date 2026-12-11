package keeper

// handler_test.go —— 命中处理链测试（b1-spec R4.1~R4.4，AC3 排队面+AC4，M-44）：
// 全链（命中→登记→读信→spawn→stdout/stderr 落档→done）、基线过滤、撤回跳过与
// 混合批、双坐标并行、基线跨重启持久化、频控、同坐标排队串行、坐标 ID 解析与
// 墓碑查询。桩执行端与历史接口桩基建见 roundstub_test.go 头注。

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"aiteam/internal/store"
)

// TestHandleHitFullChain 断言面①（AC4 全链）：命中→登记→读信（历史接口，
// keeper 请求 UA=aiteam-keeper/ 前缀+零 /mailbox /poll 路径）→spawn 桩→
// stdout/stderr 落档→终态 done（cli_session_id=执行端 stdout sessionId）。
// 链形=接管（存量全基线）→新消息到达命中→拉起回合——真实 keeper 生命周期形态。
func TestHandleHitFullChain(t *testing.T) {
	env := newRoundEnv(t, roundEnvOpts{mode: "ok"})
	coord := env.targets[0]

	// 接管期：存量消息 1..5 全部落基线前（基线=历史接口全局最大 seq=5），
	// 登记 skipped（baseline）留痕零 spawn。
	env.srv.seed(
		roundMsg{Seq: 1, Body: "存量消息一"},
		roundMsg{Seq: 2, Body: "存量消息二"},
		roundMsg{Seq: 3, Body: "存量消息三"},
		roundMsg{Seq: 4, Body: "存量消息四"},
		roundMsg{Seq: 5, Body: "存量消息五"},
	)
	env.hit(coord, 1, 2, 3, 4, 5)
	row1 := env.lastRunRow(coord)
	row1 = env.waitForRunState(row1.ID, "skipped")
	if row1.SkippedReason != "baseline" {
		t.Fatalf("接管期存量命中应 skipped(baseline)，got %q", row1.SkippedReason)
	}
	if row1.BaselineSeq == nil || *row1.BaselineSeq != 5 {
		t.Fatalf("基线应落表=5（历史接口全局最大 seq），got %v", row1.BaselineSeq)
	}
	for _, sc := range row1.MessageSeqs {
		if sc.Class != "baseline" {
			t.Fatalf("批内 seq=%d 应标 baseline，got %s", sc.Seq, sc.Class)
		}
	}
	if got := env.srv.descCallCount(); got != 1 {
		t.Fatalf("基线取值应恰 1 次历史接口 desc 请求，got %d", got)
	}

	// 新消息到达（seq 6 > 基线）→命中→登记→读信→spawn→done。
	env.srv.seed(roundMsg{Seq: 6, Body: "全链测试消息 正文含空格与\"引号\""})
	env.hit(coord, 6)
	row2 := env.lastRunRow(coord)
	row2 = env.waitForRunState(row2.ID, "done")

	if row2.FailReason != "" || row2.SkippedReason != "" {
		t.Fatalf("正常回合不应带失败/跳过分类: fail=%q skip=%q", row2.FailReason, row2.SkippedReason)
	}
	if row2.CliSessionID != "stub-cli-session-1" {
		t.Fatalf("cli_session_id 应取自执行端 stdout JSON sessionId，got %q", row2.CliSessionID)
	}
	if row2.PID <= 0 || row2.StartedAt == "" || row2.FinishedAt == "" {
		t.Fatalf("done 行应带 pid/started_at/finished_at: pid=%d started=%q finished=%q",
			row2.PID, row2.StartedAt, row2.FinishedAt)
	}
	if row2.Truncated {
		t.Fatal("未超限消息不应置 truncated")
	}
	if !strings.Contains(row2.Stdout, "stub 回合完成") {
		t.Fatalf("stdout 应落档执行端输出，got: %s", row2.Stdout)
	}
	if row2.Stderr != "" {
		t.Fatalf("ok 桩无 stderr 输出，got: %s", row2.Stderr)
	}
	if len(row2.MessageSeqs) != 1 || row2.MessageSeqs[0].Seq != 6 || row2.MessageSeqs[0].Class != "runnable" {
		t.Fatalf("批内分类应为 [{6 runnable}]，got %+v", row2.MessageSeqs)
	}
	if row2.BaselineSeq == nil || *row2.BaselineSeq != 5 {
		t.Fatalf("第二事件行应延续基线 5 落表，got %v", row2.BaselineSeq)
	}

	// AC4③：keeper 全部 HTTP 请求带专属 UA+零信箱路径。
	for _, r := range env.srv.requestLog() {
		if !strings.HasPrefix(r.UA, "aiteam-keeper/") {
			t.Fatalf("keeper HTTP 请求 UA 应为 aiteam-keeper/ 前缀，got %q（path=%s）", r.UA, r.Path)
		}
	}
	if n := env.srv.mailboxOrPollCalls(); n != 0 {
		t.Fatalf("keeper 进程应零信箱接口（mailbox/poll）调用，got %d", n)
	}
	if got := env.srv.descCallCount(); got != 1 {
		t.Fatalf("第二事件不应重取基线（desc 请求应恒 1），got %d", got)
	}

	// prompt 落档文件在坐标 DATA 目录。
	promptPath := env.coordDataDir(coord) + "/prompt-6.md"
	if _, err := os.Stat(promptPath); err != nil {
		t.Fatalf("prompt 落档文件应存在（%s）: %v", promptPath, err)
	}
}

// TestBaselineBacklogSkipped 断言面②（AC4④①）：基线前积压不拉起、登记
// skipped 分类 baseline 留痕、零 spawn（行未起跑 pid=0 started_at 空）。
func TestBaselineBacklogSkipped(t *testing.T) {
	env := newRoundEnv(t, roundEnvOpts{mode: "echo"})
	coord := env.targets[0]
	env.srv.seed(
		roundMsg{Seq: 1, Body: "积压一"},
		roundMsg{Seq: 2, Body: "积压二"},
		roundMsg{Seq: 3, Body: "积压三"},
	)

	env.hit(coord, 1, 2, 3)
	row := env.lastRunRow(coord)
	row = env.waitForRunState(row.ID, "skipped")

	if row.SkippedReason != "baseline" {
		t.Fatalf("基线前积压应 skipped(baseline)，got %q", row.SkippedReason)
	}
	if row.BaselineSeq == nil || *row.BaselineSeq != 3 {
		t.Fatalf("基线应=全局最大 seq 3，got %v", row.BaselineSeq)
	}
	if row.PID != 0 || row.StartedAt != "" {
		t.Fatalf("skipped 行不应起跑: pid=%d started_at=%q", row.PID, row.StartedAt)
	}
	if len(row.MessageSeqs) != 3 {
		t.Fatalf("批内应逐消息 3 条分类，got %+v", row.MessageSeqs)
	}
	if got := env.srv.descCallCount(); got != 1 {
		t.Fatalf("首次接管应恰 1 次 desc 基线取值，got %d", got)
	}
	// 日志留痕面（R4.2 候用户/总控裁的可观测入口）。
	if !strings.Contains(env.logBuf.String(), "baseline") {
		t.Fatalf("基线跳过应记日志留痕，日志:\n%s", env.logBuf.String())
	}
}

// TestBaselineExplicitOverride 断言面②补形：keeper.json baseline_seq 显式覆盖
// 自动取值（R4.2）——零 desc 请求、基线=配置值。
func TestBaselineExplicitOverride(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1",
		Role: "executor_x", BaselineSeq: 10})
	env := newRoundEnv(t, roundEnvOpts{mode: "echo", targets: []KeeperTarget{c}})
	env.srv.seed(roundMsg{Seq: 3, Body: "积压三"})

	env.hit(c, 3)
	row := env.lastRunRow(c)
	row = env.waitForRunState(row.ID, "skipped")

	if row.SkippedReason != "baseline" {
		t.Fatalf("seq 3 ≤ 显式基线 10 应 skipped(baseline)，got %q", row.SkippedReason)
	}
	if row.BaselineSeq == nil || *row.BaselineSeq != 10 {
		t.Fatalf("基线应=配置显式值 10，got %v", row.BaselineSeq)
	}
	if got := env.srv.descCallCount(); got != 0 {
		t.Fatalf("显式基线覆盖下不应请求历史接口 desc，got %d", got)
	}
}

// TestRecallSkipAndMixedBatch 断言面③（AC4④②）：撤回命中跳过（skipped recalled）
// 零 spawn；混合批一条事件行逐消息分类、可跑子集进 prompt（撤回正文零进面）。
func TestRecallSkipAndMixedBatch(t *testing.T) {
	env := newRoundEnv(t, roundEnvOpts{mode: "echo"})
	coord := env.targets[0]

	// 接管期：基线=5。
	env.srv.seed(
		roundMsg{Seq: 1, Body: "存量一"}, roundMsg{Seq: 2, Body: "存量二"},
		roundMsg{Seq: 3, Body: "存量三"}, roundMsg{Seq: 4, Body: "存量四"},
		roundMsg{Seq: 5, Body: "存量五"},
	)
	env.hit(coord, 1, 2, 3, 4, 5)
	row1 := env.lastRunRow(coord)
	env.waitForRunState(row1.ID, "skipped")

	// 混合批：seq 6 可跑 + seq 7 撤回（墓碑）→一条事件行、逐消息分类、
	// 可跑子集进 prompt。
	env.srv.seed(
		roundMsg{Seq: 6, Body: "可跑消息六"},
		roundMsg{Seq: 7, Body: "撤回消息七"},
	)
	env.seedTombstone(7)
	env.hit(coord, 6, 7)
	row2 := env.lastRunRow(coord)
	row2 = env.waitForRunState(row2.ID, "done")

	if len(row2.MessageSeqs) != 2 {
		t.Fatalf("混合批应单事件行含 2 条逐消息分类，got %+v", row2.MessageSeqs)
	}
	if row2.MessageSeqs[0].Seq != 6 || row2.MessageSeqs[0].Class != "runnable" {
		t.Fatalf("seq 6 应标 runnable，got %+v", row2.MessageSeqs[0])
	}
	if row2.MessageSeqs[1].Seq != 7 || row2.MessageSeqs[1].Class != "recalled" {
		t.Fatalf("seq 7 应标 recalled，got %+v", row2.MessageSeqs[1])
	}

	// echo 快照断言可跑子集进 prompt：撤回正文零进面。
	row2 = env.runRowByID(row2.ID)
	echo := parseEchoPayload(t, row2.Stdout)
	msg := echoMessage(echo)
	if !strings.Contains(msg, "可跑消息六") || !strings.Contains(msg, "[seq=6") {
		t.Fatalf("prompt 消息应含可跑子集 seq=6，got: %s", msg)
	}
	if strings.Contains(msg, "撤回消息七") || strings.Contains(msg, "[seq=7") {
		t.Fatalf("撤回消息不得进 prompt，got: %s", msg)
	}

	// 全批撤回（无可跑）→skipped（recalled）零 spawn。
	env.srv.seed(roundMsg{Seq: 8, Body: "撤回消息八"})
	env.seedTombstone(8)
	env.hit(coord, 8)
	row3 := env.lastRunRow(coord)
	row3 = env.waitForRunState(row3.ID, "skipped")
	if row3.SkippedReason != "recalled" {
		t.Fatalf("全批撤回应 skipped(recalled)，got %q", row3.SkippedReason)
	}
	if row3.PID != 0 || row3.StartedAt != "" {
		t.Fatalf("撤回跳过不应起跑: pid=%d started_at=%q", row3.PID, row3.StartedAt)
	}

	// 基线+撤回混合无可跑：跳过分类优先取 recalled（更具体的候裁原因）。
	env.srv.seed(roundMsg{Seq: 9, Body: "撤回消息九"})
	env.seedTombstone(9)
	env.hit(coord, 5, 9) // seq 5 ≤ 基线（baseline）+seq 9 墓碑（recalled）
	row4 := env.lastRunRow(coord)
	row4 = env.waitForRunState(row4.ID, "skipped")
	if row4.SkippedReason != "recalled" {
		t.Fatalf("基线+撤回混合无可跑应 skipped(recalled)，got %q", row4.SkippedReason)
	}
	if len(row4.MessageSeqs) != 2 {
		t.Fatalf("混合无可跑仍应单事件行逐消息分类，got %+v", row4.MessageSeqs)
	}
}

// TestDualCoordParallelNoDataDirCollision 断言面④（AC4④④）：双坐标并行回合
// 无冲突——两回合同时在途（gated 桩门控并行窗口）、独立 DATA 目录互不串写
// （逐坐标 echo 环境断言 ZCODE_DATA_BASE_DIR 各归其位）。
func TestDualCoordParallelNoDataDirCollision(t *testing.T) {
	dir := t.TempDir()
	cwd1 := mkDir(t, dir, "ws1")
	cwd2 := mkDir(t, dir, "ws2")
	t1 := KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x", Cwd: cwd1}
	t2 := KeeperTarget{Project: "proj1", Column: "col1", Session: "s2", Role: "controller", Cwd: cwd2}
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "gated",
		targets:     []KeeperTarget{t1, t2},
		preRegister: []store.KeeperRunInput{baselinePreRun(t1, 1), baselinePreRun(t2, 1)},
	})

	env.srv.seed(
		roundMsg{Seq: 2, Body: "坐标一消息", Sender: "ctl"},
		roundMsg{Seq: 3, Body: "坐标二消息", Sender: "ctl"},
	)
	env.hit(t1, 2)
	env.hit(t2, 3)

	// 并行窗口：两坐标回合同处于 running（gated 门控下互不阻塞）。窗口 30s
	// （与 waitForRunState 同口径——executeRun 全链重负载下 5s 级窗可破）。
	deadline := time.Now().Add(30 * time.Second)
	var row1, row2 store.KeeperRun
	for time.Now().Before(deadline) {
		row1 = env.lastRunRow(t1)
		row2 = env.lastRunRow(t2)
		if row1.State == "running" && row2.State == "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if row1.State != "running" || row2.State != "running" {
		t.Fatalf("双坐标回合应同时在途（有界并行），got t1=%s t2=%s\n日志:\n%s",
			row1.State, row2.State, env.logBuf.String())
	}

	// 独立 DATA 目录互不串写：逐坐标 prompt 落位各自目录。
	prompt1 := env.coordDataDir(t1) + "/prompt-2.md"
	prompt2 := env.coordDataDir(t2) + "/prompt-3.md"
	if _, err := os.Stat(prompt1); err != nil {
		t.Fatalf("坐标一 prompt 应落位自身 DATA 目录: %v", err)
	}
	if _, err := os.Stat(prompt2); err != nil {
		t.Fatalf("坐标二 prompt 应落位自身 DATA 目录: %v", err)
	}
	if _, err := os.Stat(env.coordDataDir(t2) + "/prompt-2.md"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("坐标二 DATA 目录不应出现坐标一的 prompt 文件（串写）: %v", err)
	}

	// 释放后两回合均 done；逐坐标 echo 环境断言 DATA 目录各归其位。
	env.releaseRun(t1, 2)
	env.releaseRun(t2, 3)
	row1 = env.waitForRunState(row1.ID, "done")
	row2 = env.waitForRunState(row2.ID, "done")
	env1 := parseEchoPayload(t, row1.Stdout)
	env2 := parseEchoPayload(t, row2.Stdout)
	if got := env1.Env["ZCODE_DATA_BASE_DIR"]; got != env.coordDataDir(t1) {
		t.Fatalf("坐标一 ZCODE_DATA_BASE_DIR 应为 %s，got %s", env.coordDataDir(t1), got)
	}
	if got := env2.Env["ZCODE_DATA_BASE_DIR"]; got != env.coordDataDir(t2) {
		t.Fatalf("坐标二 ZCODE_DATA_BASE_DIR 应为 %s，got %s", env.coordDataDir(t2), got)
	}
}

// TestBaselinePersistsAcrossRestart 断言面⑤（AC4④⑤）：基线跨重启持久化——
// keeper 重建（同库新 handler）后停机期到达消息照常拉起（基线不重取）。
func TestBaselinePersistsAcrossRestart(t *testing.T) {
	env := newRoundEnv(t, roundEnvOpts{mode: "echo"})
	coord := env.targets[0]

	// 第一实例：接管取基线=5。
	env.srv.seed(
		roundMsg{Seq: 1, Body: "存量一"}, roundMsg{Seq: 2, Body: "存量二"},
		roundMsg{Seq: 3, Body: "存量三"}, roundMsg{Seq: 4, Body: "存量四"},
		roundMsg{Seq: 5, Body: "存量五"},
	)
	env.hit(coord, 1, 2, 3, 4, 5)
	row1 := env.lastRunRow(coord)
	env.waitForRunState(row1.ID, "skipped")
	if got := env.srv.descCallCount(); got != 1 {
		t.Fatalf("首次接管应恰 1 次 desc 取值，got %d", got)
	}

	// keeper 重建（同库）：store 关闭重开+handler 重建（NewLoop+handler 重建形态）。
	dbPath := env.cfg.DBPath
	if err := env.st.Close(); err != nil {
		t.Fatalf("关闭旧 store 失败: %v", err)
	}
	st2, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("重开同库失败: %v", err)
	}
	env.t.Cleanup(func() { _ = st2.Close() })
	env.st = st2
	env.h = NewHitHandler(env.cfg, st2, HandlerOpts{HTTPClient: env.srv.srv.Client(), Logger: env.h.logger})

	// 停机期消息到达（seq 7）→命中→不因重启重取基线（desc 恒 1）→照常拉起。
	env.srv.seed(roundMsg{Seq: 7, Body: "停机期消息"})
	env.hit(coord, 7)
	row2 := env.lastRunRow(coord)
	row2 = env.waitForRunState(row2.ID, "done")

	if got := env.srv.descCallCount(); got != 1 {
		t.Fatalf("重启后不应重取基线（desc 请求应恒 1），got %d", got)
	}
	if row2.BaselineSeq == nil || *row2.BaselineSeq != 5 {
		t.Fatalf("重启后回合基线应恢复自登记表（=5），got %v", row2.BaselineSeq)
	}
	if row2.CliSessionID != "echo-session" || !strings.Contains(row2.Stdout, `"sessionId":"echo-session"`) {
		t.Fatalf("停机期消息应照常拉起回合（echo 桩 done）: cli_session_id=%q stdout: %s", row2.CliSessionID, row2.Stdout)
	}
}

// TestRateLimitSkip 断言面⑥：1h 内起跑数达 max_runs_per_hour→skipped（ratelimit）
// 零 spawn 留痕候裁。
func TestRateLimitSkip(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:           "ok",
		targets:        []KeeperTarget{c},
		maxRunsPerHour: 1,
		preRegister:    []store.KeeperRunInput{baselinePreRun(c, 1)},
	})

	// 第 1 轮：正常起跑（1h 起跑数=1，达上限）。
	env.srv.seed(roundMsg{Seq: 2, Body: "第一轮消息"})
	env.hit(c, 2)
	row1 := env.lastRunRow(c)
	row1 = env.waitForRunState(row1.ID, "done")

	// 第 2 轮：频控命中→skipped(ratelimit) 零 spawn。
	env.srv.seed(roundMsg{Seq: 3, Body: "第二轮消息"})
	env.hit(c, 3)
	row2 := env.lastRunRow(c)
	row2 = env.waitForRunState(row2.ID, "skipped")

	if row2.SkippedReason != "ratelimit" {
		t.Fatalf("超频命中应 skipped(ratelimit)，got %q", row2.SkippedReason)
	}
	if row2.PID != 0 || row2.StartedAt != "" {
		t.Fatalf("频控跳过不应起跑: pid=%d started_at=%q", row2.PID, row2.StartedAt)
	}
	if !strings.Contains(env.logBuf.String(), "ratelimit") {
		t.Fatalf("频控留痕应记日志，日志:\n%s", env.logBuf.String())
	}
}

// TestQueueSerialPerCoord AC3 排队断言面：回合执行中再命中→登记排队（queued
// 不并发不丢弃）；回合退出后按 event_seq 序起跑队首。
func TestQueueSerialPerCoord(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "gated",
		targets:     []KeeperTarget{c},
		preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)},
	})

	env.srv.seed(
		roundMsg{Seq: 10, Body: "事件一消息"},
		roundMsg{Seq: 11, Body: "事件二消息"},
		roundMsg{Seq: 12, Body: "事件三消息"},
	)

	// 事件一：running（gated 长驻）。
	env.hit(c, 10)
	row1 := env.lastRunRow(c)
	row1 = env.waitForRunState(row1.ID, "running")

	// 事件二/三：执行中再命中→登记排队（queued 不并发不丢弃）。
	env.hit(c, 11)
	env.hit(c, 12)
	rows := env.runRows(c)
	// rows[0]=基线预置行（终态），rows[1..3]=三事件行。
	if len(rows) != 4 {
		t.Fatalf("基线预置行+三事件应四登记行，got %d", len(rows))
	}
	if rows[0].State != "skipped" {
		t.Fatalf("基线预置行应为终态（不进调度），got %s", rows[0].State)
	}
	row2, row3 := rows[2], rows[3]
	if row2.State != "queued" || row3.State != "queued" {
		t.Fatalf("执行中再命中应登记排队，got row2=%s row3=%s", row2.State, row3.State)
	}
	if row2.PID != 0 || row3.PID != 0 || row2.StartedAt != "" || row3.StartedAt != "" {
		t.Fatalf("queued 行不应起跑: row2 pid=%d started=%q, row3 pid=%d started=%q",
			row2.PID, row2.StartedAt, row3.PID, row3.StartedAt)
	}
	// running 恒 1：观察窗内排队行不并发起跑。
	for i := 0; i < 3; i++ {
		time.Sleep(150 * time.Millisecond)
		rows = env.runRows(c)
		if rows[1].State != "running" || rows[2].State != "queued" || rows[3].State != "queued" {
			t.Fatalf("running 恒 1 断言失败（第 %d 轮）: row1=%s row2=%s row3=%s",
				i, rows[1].State, rows[2].State, rows[3].State)
		}
	}

	// 事件一退出→按 event_seq 序起跑队首（先 11 后 12）。
	env.releaseRun(c, 10)
	row1 = env.waitForRunState(row1.ID, "done")
	row2 = env.waitForRunState(row2.ID, "running")
	if rows := env.runRows(c); rows[3].State != "queued" {
		t.Fatalf("队首（event_seq=11）起跑期 event_seq=12 应保持排队，got %s", rows[3].State)
	}
	env.releaseRun(c, 11)
	row2 = env.waitForRunState(row2.ID, "done")
	row3 = env.waitForRunState(row3.ID, "running")
	env.releaseRun(c, 12)
	row3 = env.waitForRunState(row3.ID, "done")

	if !(row1.FinishedAt <= row2.StartedAt) || !(row2.FinishedAt <= row3.StartedAt) {
		t.Fatalf("串行时序应后队起跑不早于前队退出: r1 fin=%q r2 start=%q fin=%q r3 start=%q",
			row1.FinishedAt, row2.StartedAt, row2.FinishedAt, row3.StartedAt)
	}
}

// TestResolveCoordIDsAndTombstones 坐标→库内 ID 解析与墓碑批量查询单测
// （db_path 只读直查面）。
func TestResolveCoordIDsAndTombstones(t *testing.T) {
	env := newRoundEnv(t, roundEnvOpts{mode: "echo"})
	coord := env.targets[0]

	ids, err := env.h.resolveCoordIDs(coord)
	if err != nil {
		t.Fatalf("已播种坐标应解析成功: %v", err)
	}
	if ids.projectID <= 0 || ids.columnID <= 0 || ids.sessionID <= 0 {
		t.Fatalf("解析 ID 应全为正: %+v", ids)
	}
	// 同 project/column 换未注册会话名：会话行缺失按 sessionID=0 处理（R4.2
	// 对话位点缺行按 0 的前置形态），零错误。
	ghost := coord
	ghost.Session = "ghost-session"
	ids2, err := env.h.resolveCoordIDs(ghost)
	if err != nil {
		t.Fatalf("未注册会话坐标应解析成功（sessionID=0）: %v", err)
	}
	if ids2.sessionID != 0 || ids2.projectID != ids.projectID || ids2.columnID != ids.columnID {
		t.Fatalf("未注册会话解析形态不符: %+v", ids2)
	}
	// 白名单外项目：解析报错（配置校验链已挡，此处为防御面兜底）。
	if _, err := env.h.resolveCoordIDs(KeeperTarget{Project: "ghost-proj", Column: "x", Session: "y", Role: "z"}); err == nil {
		t.Fatal("未播种项目应解析报错")
	}

	// 墓碑批量查询。
	env.seedTombstone(5)
	env.seedTombstone(7)
	tombs, err := env.h.tombstonedSeqs([]int64{4, 5, 6, 7})
	if err != nil {
		t.Fatalf("墓碑查询失败: %v", err)
	}
	if !tombs[5] || !tombs[7] || tombs[4] || tombs[6] {
		t.Fatalf("墓碑查询结果不符: %+v", tombs)
	}
}

// TestShutdownKillTreeSpawnedInStoppingWindow P2-1 停机与起跑交错：信号到达落在
// 「dispatch 放行后 setTree 前」的窗——executeRun 已过 dispatch 停机位检查、树
// 未及登记，Shutdown 的树快照取不到它（红态=快照外树无人杀，wg.Wait 拖到 run
// 时限）。确定性编排：
//  1. 历史接口挂起门把 executeRun 停在读信位（dispatch 已放行——窗内）；
//  2. 停在门内时测试占住连接池唯一连接（store MaxOpenConns=1）；放行门后读信
//     完成，executeRun 停在位点直查（executeRun 步骤⑤）等连接——窗内第二停泊
//     位，此时读信已成功、spawn 段尚未起跑；
//  3. ctx 取消+stopping 置位（生产停机序 cli/keeper.go：信号 ctx 取消→Shutdown）
//     ——停泊位上零 HTTP 在途（历史请求已收讫；store 调用不走 handler ctx，
//     停泊的位点直查不受取消影响）；
//  4. 释放连接：spawn 长眠桩→MarkRunning→setTree（修复后同临界区见 stopping
//     立即 KillTree→Wait 返回→requeue→wg 排空→Shutdown 快速返回）。
//
// 停泊位②到读信收讫间有前沿余量（500ms≫localhost 往返——裁量登记：非信号式
// 同步点，读信成功与位点直查间无生产观测面；失手形态=读信中断行保持 queued
// 零树，「起跑交错窗」留痕断言显式定性）。
func TestShutdownKillTreeSpawnedInStoppingWindow(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:              "sleep",                                      // 长眠桩：唯一能让 Shutdown 快速返回的动线=setTree 立即杀
		runTimeoutSeconds: 25,                                           // 红态自然终点（wg.Wait 拖到时限才杀树）——远超断言界 10s
		cancelableCtx:     true,                                         // 生产形态=信号 ctx；停机序 ctx 取消→Shutdown（cli/keeper.go）
		preRegister:       []store.KeeperRunInput{baselinePreRun(c, 5)}, // 跳过 desc 取值链（desc 请求会撞挂起门）
	})
	coord := env.targets[0]
	env.srv.seed(roundMsg{Seq: 6, Body: "停机交错窗消息"})
	env.srv.holdMessages()

	// ① dispatch 放行→executeRun 停在历史接口读信位（窗内第一停泊位）。
	env.hit(coord, 6)
	run := env.lastRunRow(coord)
	waitFor(t, "读信请求到达挂起门（窗内锚点）", func() bool {
		return env.srv.heldMessageRequests() >= 1
	})

	// ② 占住连接池唯一连接（store MaxOpenConns=1）——executeRun 停在门内，
	//    数据库空闲，占连必成（确定性）。
	conn, err := env.st.DB.Conn(context.Background())
	if err != nil {
		t.Fatalf("占住池连接失败: %v", err)
	}

	// ③ 放行门：读信完成→executeRun 停在位点直查等连接（窗内第二停泊位——
	//    读信已收讫、树未起）。前沿余量后取消 ctx（零 HTTP 在途）。
	env.srv.releaseMessages()
	time.Sleep(500 * time.Millisecond)
	env.cancelCtx()

	// ④ 停机序（生产形态）：Shutdown 置停机位+定树快照——同步观测 stopping。
	shutdownDone := make(chan struct{})
	go func() {
		env.h.Shutdown()
		close(shutdownDone)
	}()
	waitFor(t, "stopping 置位（树快照已定）", func() bool {
		env.h.mu.Lock()
		defer env.h.mu.Unlock()
		return env.h.stopping
	})

	// ⑤ 释放连接：位点直查放行→落盘→spawn 长眠桩→MarkRunning→setTree
	//    （修复后：同临界区见 stopping 立即 KillTree）。
	if err := conn.Close(); err != nil {
		t.Fatalf("释放池连接失败: %v", err)
	}
	select {
	case <-shutdownDone:
	case <-time.After(10 * time.Second):
		t.Fatalf("Shutdown 未在连接释放后 10s 内返回——树未在 setTree 临界区被立即杀\n（红态形态：wg.Wait 拖到 run 时限 25s 才杀树）\n日志:\n%s",
			env.logBuf.String())
	}

	// ⑥ 行落 queued 中断形态（running→queued：pid/started_at 清零、零失败/跳过
	//    分类——基础设施中断非回合自身失败，R5.2 重启续跑语义）。
	row := env.waitForRunState(run.ID, "queued")
	if row.FailReason != "" || row.SkippedReason != "" {
		t.Fatalf("停机中断行应零失败/跳过分类: fail=%q skip=%q", row.FailReason, row.SkippedReason)
	}
	if row.PID != 0 || row.StartedAt != "" {
		t.Fatalf("queued 中断行应 pid/started_at 清零: pid=%d started_at=%q", row.PID, row.StartedAt)
	}
	if !strings.Contains(env.logBuf.String(), "起跑交错窗") {
		t.Fatalf("修复位应留痕（setTree 见 stopping 立即杀），日志:\n%s", env.logBuf.String())
	}
}
