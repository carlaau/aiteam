package keeper

// proc_test.go —— 进程树归属/杀树/启动回收/优雅停机测试（b1-spec R5.2~R5.6/AC6，
// M-44，T5）：树杀嵌套形态（孙进程一并灭）、启动回收三步序（running→queued+
// queued_at 序保留+cli_session_id 恒空）、遗留树清扫（身份核验通过杀整树→单回合
// 续跑无并发）、清扫防误杀（陈旧 pid 身份不符 skipped 清扫）、优雅停机（杀树+
// 重排队+st 关闭零噪声）、R5.1 起跑前失败分类锚（cwd 丢失/可执行文件不存在/
// spawn 失败）。树形态桩入口 TestProcTreeStubEntry（re-exec 形态，同
// roundstub_test.go 机制——TestMain 分流后 -test.run 过滤）；脱敏层测试见
// log_test.go。

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"aiteam/internal/store"
)

// ─────────────────────────────────────────────────────────────────────────────
// 树形态桩（re-exec 分流入口）
// ─────────────────────────────────────────────────────────────────────────────

// TestProcTreeStubEntry 树形态桩入口：正常 go test 运行（os.Args 无 --mode=）时
// Skip；桩形态按模式执行：
//   - sleeper：自身 pid 写 --pid-file 后长眠（树杀/清扫的「活进程」载体）；
//   - tree：spawn 孙进程（re-exec sleeper，孙 pid 写 --gc-pid-file）后长眠
//     （嵌套树形态——杀树/清扫断言孙进程一并灭，R5.3）；
//   - exitfast：立即退 0（「已死 pid」载体——登记行指向已消亡进程的清扫形态）。
func TestProcTreeStubEntry(t *testing.T) {
	mode, args := roundStubMode()
	if mode == "" {
		t.Skip("树形态桩入口：仅经模板 re-exec（--mode=）形态运行")
	}
	switch mode {
	case "sleeper":
		if pf := roundArgValue(args, "pid-file"); pf != "" {
			_ = os.WriteFile(pf, []byte(strconv.Itoa(os.Getpid())), 0o644)
		}
		time.Sleep(10 * time.Minute) // 长眠：等树杀（测试断言进程消失）
		os.Exit(0)
	case "tree":
		pf := roundArgValue(args, "pid-file")
		gcf := roundArgValue(args, "gc-pid-file")
		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		gc := exec.Command(exe, "-test.run", "TestProcTreeStubEntry", "--", "--mode=sleeper", "--pid-file", gcf)
		if err := gc.Start(); err != nil {
			os.Exit(3)
		}
		if gcf != "" { // 孙进程 pid 落档（测试观测面）
			_ = os.WriteFile(gcf, []byte(strconv.Itoa(gc.Process.Pid)), 0o644)
		}
		if pf != "" { // 树根（自身）pid 落档（登记 pid=树根 pid 语义核对面）
			_ = os.WriteFile(pf, []byte(strconv.Itoa(os.Getpid())), 0o644)
		}
		time.Sleep(10 * time.Minute)
		os.Exit(0)
	case "exitfast":
		os.Exit(0)
	}
	os.Exit(1) // 未知模式（测试断言该形态不出现）
}

// treeStubArgs 树形态桩命令行（tree/sleeper 形态复用）。
func treeStubArgs(mode, pidFile, gcPidFile string) []string {
	args := []string{mustTestBin(), "-test.run", "TestProcTreeStubEntry", "--", "--mode=" + mode}
	if pidFile != "" {
		args = append(args, "--pid-file", pidFile)
	}
	if gcPidFile != "" {
		args = append(args, "--gc-pid-file", gcPidFile)
	}
	return args
}

func mustTestBin() string {
	bin, err := os.Executable()
	if err != nil {
		panic("解析测试二进制路径失败: " + err.Error())
	}
	return bin
}

// waitForFile 轮询等文件出现并读回（超时 Fatal；窗口 30s——全仓并发负载下
// 桩子进程起跑可被其他包测试抢核拖慢）。
func waitForFile(t *testing.T, path string) []byte {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			return b
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待文件 %s 出现超时", path)
	return nil
}

// stopTree 树柄收尾（杀+等+释放——测试清理/断言后的统一收尾路径）。Wait 的
// err=非零退出的 exec 同文形态（被杀树 code!=0 必带 err）——只对系统面失败
// （code==-1）Fatal。
func stopTree(t *testing.T, tree *ProcTree) {
	t.Helper()
	if err := tree.KillTree(); err != nil {
		t.Fatalf("KillTree 失败: %v", err)
	}
	code, err := tree.Wait()
	if err != nil && code == -1 {
		t.Fatalf("Wait 系统面失败: %v", err)
	}
	tree.Release()
}

// ─────────────────────────────────────────────────────────────────────────────
// R5.3 进程树归属与杀树
// ─────────────────────────────────────────────────────────────────────────────

// TestProcTreeKillTreeNestedGrandchild R5.3 树杀断言：startTree 起跑树形态桩
// （根 spawn 孙进程）→KillTree→根与孙一并灭（嵌套形态孙进程不逃逸——Windows=
// Job Object 继承覆盖，Unix=进程组随组继承）。附带核登记 pid=树根 pid 语义
// （桩自写 pid == tree.Pid()）。
func TestProcTreeKillTreeNestedGrandchild(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "root.pid")
	gcf := filepath.Join(dir, "gc.pid")

	tree, err := startTree(treeStubArgs("tree", pf, gcf), dir, nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("startTree 失败: %v", err)
	}
	rootPid := tree.Pid()
	if got, _ := strconv.Atoi(string(waitForFile(t, pf))); got != rootPid {
		t.Fatalf("登记 pid 应=树根 pid（桩自写 %d），got %d", got, rootPid)
	}
	gcPid, err := strconv.Atoi(string(waitForFile(t, gcf)))
	if err != nil {
		t.Fatalf("孙 pid 解析失败: %v", err)
	}
	// 存活核验+创建时刻基线捕获走 queryProcInfo（零句柄滞留）——procAlive
	// （os.FindProcess 形态）每次探测滞留一只句柄，杀后僵尸对象不灭判死必假阳；
	// 基线供 waitForProcGoneSince 判 pid 复用（全仓并发进程风暴形态）。
	if _, alive := queryProcInfo(rootPid); !alive {
		t.Fatalf("根进程 %d 应存活", rootPid)
	}
	if _, alive := queryProcInfo(gcPid); !alive {
		t.Fatalf("孙进程 %d 应存活", gcPid)
	}
	rootCreated, gcCreated := captureProcCreated(rootPid), captureProcCreated(gcPid)

	stopTree(t, tree)
	waitForProcGoneSince(t, rootPid, rootCreated)
	waitForProcGoneSince(t, gcPid, gcCreated) // 孙进程一并灭（嵌套形态断言）
}

// ─────────────────────────────────────────────────────────────────────────────
// R5.4② 启动回收：running→queued
// ─────────────────────────────────────────────────────────────────────────────

// TestStartupRecoveryRequeue 启动回收迁移断言（AC6）：running 在途登记行→
// RecoverStartup→queued 供续跑；queued_at 序保留；cli_session_id 恒空（中断回合
// 从未解析 stdout）；pid/started_at 清零（queued 行不变量）。pid 载体=已消亡桩
// 进程（exitfast）；登记行 started_at 预置未来时刻（fixture 面——即便 pid 被系统
// 复用给新进程，新进程创建时刻必早于未来 started_at，身份核验必不符，清扫绝不
// 误杀，测试只断言迁移不变量）。
func TestStartupRecoveryRequeue(t *testing.T) {
	env := newRoundEnv(t, roundEnvOpts{})
	coord := env.targets[0]
	baseline := int64(1)

	// 已死 pid 载体：exitfast 桩起跑即退。
	deadTree, err := startTree(treeStubArgs("exitfast", "", ""), t.TempDir(), nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("startTree 失败: %v", err)
	}
	_, _ = deadTree.Wait()
	deadTree.Release()
	deadPid := deadTree.Pid()

	row, err := env.st.InsertKeeperRun(store.KeeperRunInput{
		Project: coord.Project, ColumnCode: coord.Column, Session: coord.Session, Role: coord.Role,
		EventSeq: 42, BaselineSeq: &baseline,
		MessageSeqs: []store.SeqClass{{Seq: 2, Class: store.SeqClassRunnable}},
	})
	if err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if err := env.st.MarkKeeperRunRunning(row.ID, int64(deadPid)); err != nil {
		t.Fatalf("running 迁移失败: %v", err)
	}
	before, err := env.st.GetKeeperRunByID(row.ID)
	if err != nil {
		t.Fatalf("读行失败: %v", err)
	}
	// fixture：started_at 预置未来 1h（见函数头注——清扫绝不误杀的保险面）。
	future := time.Now().UTC().Add(time.Hour).Format(isoLayout)
	if _, err := env.st.DB.Exec(`UPDATE keeper_runs SET started_at = ? WHERE id = ?`, future, row.ID); err != nil {
		t.Fatalf("预置 started_at 失败: %v", err)
	}

	if err := RecoverStartup(env.cfg, env.st, env.logger()); err != nil {
		t.Fatalf("RecoverStartup 失败: %v", err)
	}

	after, err := env.st.GetKeeperRunByID(row.ID)
	if err != nil {
		t.Fatalf("读行失败: %v", err)
	}
	if after.State != store.KeeperRunQueued {
		t.Fatalf("running 应回收为 queued，got %s", after.State)
	}
	if after.QueuedAt != before.QueuedAt {
		t.Fatalf("queued_at 序应保留: before=%q after=%q", before.QueuedAt, after.QueuedAt)
	}
	if after.CliSessionID != "" {
		t.Fatalf("被中断行 cli_session_id 应恒空，got %q", after.CliSessionID)
	}
	if after.PID != 0 || after.StartedAt != "" {
		t.Fatalf("回收行应清 pid/started_at（queued 行不变量）: pid=%d started_at=%q", after.PID, after.StartedAt)
	}
	if after.FailReason != "" || after.SkippedReason != "" {
		t.Fatalf("基础设施中断非回合自身失败: fail=%q skip=%q", after.FailReason, after.SkippedReason)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// R5.4① 遗留树清扫 + 单回合续跑
// ─────────────────────────────────────────────────────────────────────────────

// TestStartupSweepKillsLeftoverSingleRerun（AC6）：登记行 running+真树在跑（根带
// 孙进程）→RecoverStartup→回收 queued→单回合续跑（无并发双 running——无新登记
// 行、原行 done、旧树先灭后起跑）。清扫杀路径按平台拆分（P1-5 修订）：Unix 双通
// 道=身份核验通过（命令行 DATA 特征+时刻双边窗）杀整树（根孙全灭）；Windows 单
// 通道=pid 仍活一律 skipped 不杀（自家遗留树已被 Job 整树灭，重启时 pid 活必非
// 自家树），断言 skip 留痕+树存活后手工收尾杀树（等价 Job 兜底灭树后的清净态）
// 再进续跑段。
func TestStartupSweepKillsLeftoverSingleRerun(t *testing.T) {
	env := newRoundEnv(t, roundEnvOpts{mode: "ok"})
	coord := env.targets[0]
	baseline := int64(1)
	env.srv.seed(roundMsg{Seq: 2, Body: "回收续跑消息"})

	// 遗留树：树形态桩（根+孙）——pid 文件落登记坐标 DATA 目录下（命令行携带
	// DATA 目录特征：R5.4① AND 双通道下 Unix 清扫身份核验须「命令行特征 且 时刻」
	// 双相符杀路径才成立；生产形态同源——keeper 起跑的回合子进程命令行本就携带
	// 坐标特征路径）。桩工作目录仍为独立 temp（cmd.Dir 不落 /proc cmdline；
	// 特征取「cwd 或 DATA」任一即可，此处以 DATA 目录形态满足）。
	coordDataDir, _ := coordinateDirs(env.cfg, coord)
	if err := os.MkdirAll(coordDataDir, 0o755); err != nil {
		t.Fatalf("建坐标 DATA 目录失败: %v", err)
	}
	dir := t.TempDir()
	pf := filepath.Join(coordDataDir, "root.pid")
	gcf := filepath.Join(coordDataDir, "gc.pid")
	leftTree, err := startTree(treeStubArgs("tree", pf, gcf), dir, nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("startTree 失败: %v", err)
	}
	rootPid := leftTree.Pid()
	if got, _ := strconv.Atoi(string(waitForFile(t, pf))); got != rootPid {
		t.Fatalf("登记 pid 应=树根 pid: stub=%d tree=%d", got, rootPid)
	}
	gcPid, err := strconv.Atoi(string(waitForFile(t, gcf)))
	if err != nil {
		t.Fatalf("孙 pid 解析失败: %v", err)
	}
	// 创建时刻基线捕获（pid 复用判灭——全仓并发进程风暴形态）。
	rootCreated, gcCreated := captureProcCreated(rootPid), captureProcCreated(gcPid)

	row, err := env.st.InsertKeeperRun(store.KeeperRunInput{
		Project: coord.Project, ColumnCode: coord.Column, Session: coord.Session, Role: coord.Role,
		EventSeq: 42, BaselineSeq: &baseline,
		MessageSeqs: []store.SeqClass{{Seq: 2, Class: store.SeqClassRunnable}},
	})
	if err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if err := env.st.MarkKeeperRunRunning(row.ID, int64(rootPid)); err != nil {
		t.Fatalf("running 迁移失败: %v", err)
	}

	// 重启语义：新装配面直接跑启动回收三步序（①清扫 ②迁移；③=下方 Dispatch）。
	if err := RecoverStartup(env.cfg, env.st, env.logger()); err != nil {
		t.Fatalf("RecoverStartup 失败: %v", err)
	}
	if runtime.GOOS == "windows" {
		// Windows 单通道形态（P1-5）：清扫应 skipped 不杀——树根与孙均存活+留痕。
		if _, alive := queryProcInfo(rootPid); !alive {
			t.Fatal("Windows 单通道清扫应 skip 不杀——树根不得被清扫灭")
		}
		if _, alive := queryProcInfo(gcPid); !alive {
			t.Fatal("Windows 单通道清扫应 skip 不杀——孙进程不得被清扫灭")
		}
		if !strings.Contains(env.logBuf.String(), "skipped 清扫") {
			t.Fatalf("Windows 单通道清扫应留 skipped 日志，日志:\n%s", env.logBuf.String())
		}
		// 手工收尾杀树（等价生产 Job 兜底灭树后的清净态），再进续跑段。
		if err := leftTree.KillTree(); err != nil {
			t.Fatalf("收尾 KillTree 失败: %v", err)
		}
	}
	_, _ = leftTree.Wait()
	leftTree.Release()
	waitForProcGoneSince(t, rootPid, rootCreated)
	waitForProcGoneSince(t, gcPid, gcCreated) // 孙进程一并灭（Unix=清扫杀/Windows=收尾杀同达）

	after, err := env.st.GetKeeperRunByID(row.ID)
	if err != nil {
		t.Fatalf("读行失败: %v", err)
	}
	if after.State != store.KeeperRunQueued || after.CliSessionID != "" {
		t.Fatalf("清扫后应 queued 且 cli_session_id 恒空: state=%s id=%q", after.State, after.CliSessionID)
	}

	// ③ 进巡检环+Dispatch 唤醒：回收行单回合续跑（无并发双 running）。
	h2 := NewHitHandler(env.cfg, env.st, HandlerOpts{
		HTTPClient: env.srv.srv.Client(), Logger: env.logger(),
	})
	h2.Dispatch()
	done := env.waitForRunState(row.ID, "done")
	rows := env.runRows(coord)
	if len(rows) != 1 {
		t.Fatalf("续跑应消费原行零新登记（单回合无并发），got %d 行", len(rows))
	}
	if done.CliSessionID == "" {
		t.Fatal("续跑完成的行应落 cli_session_id（对照中断行恒空不变量）")
	}
}

// TestStartupSweepSkipsForeignPid 清扫防误杀断言（AC6，早形态）：登记 pid 指向
// 无关活进程（先于登记行起跑的外来长眠桩，命令行与 cwd/DATA 目录特征零交集；
// 登记行 started_at 预置未来时刻——外来进程创建时刻必早于双边窗下界亦早于上界，
// 时刻判定必不符；Windows 单通道形态本就一律 skip）→skipped 清扫留痕不杀→进程
// 存活断言。晚形态（创建晚于 started_at）另见
// TestStartupSweepSkipsForeignPidCreatedAfterStarted。
func TestStartupSweepSkipsForeignPid(t *testing.T) {
	env := newRoundEnv(t, roundEnvOpts{})
	coord := env.targets[0]
	baseline := int64(1)

	// 外来进程：先起跑（其创建时刻必然早于登记行 started_at——程序序保证），
	// pid 文件落独立 temp 目录（命令行路径与坐标 cwd/DATA 目录零交集）。
	stubDir := t.TempDir()
	pf := filepath.Join(stubDir, "foreign.pid")
	foreignTree, err := startTree(treeStubArgs("sleeper", pf, ""), stubDir, nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("startTree 失败: %v", err)
	}
	t.Cleanup(func() { _ = foreignTree.KillTree(); _, _ = foreignTree.Wait(); foreignTree.Release() })
	foreignPid, err := strconv.Atoi(string(waitForFile(t, pf)))
	if err != nil {
		t.Fatalf("外来 pid 解析失败: %v", err)
	}

	row, err := env.st.InsertKeeperRun(store.KeeperRunInput{
		Project: coord.Project, ColumnCode: coord.Column, Session: coord.Session, Role: coord.Role,
		EventSeq: 42, BaselineSeq: &baseline,
		MessageSeqs: []store.SeqClass{{Seq: 2, Class: store.SeqClassRunnable}},
	})
	if err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if err := env.st.MarkKeeperRunRunning(row.ID, int64(foreignPid)); err != nil {
		t.Fatalf("running 迁移失败: %v", err)
	}
	// fixture：started_at 预置未来 1h（未来时刻取严格序——外来创建时刻既早于
	// 双边窗下界 started_at−容差、更早于上界 started_at+上界小容差，确定性出窗
	// 不符；Windows 单通道形态则一律 skip，夹具语义双保险不变）。
	future := time.Now().UTC().Add(time.Hour).Format(isoLayout)
	if _, err := env.st.DB.Exec(`UPDATE keeper_runs SET started_at = ? WHERE id = ?`, future, row.ID); err != nil {
		t.Fatalf("预置 started_at 失败: %v", err)
	}

	if err := RecoverStartup(env.cfg, env.st, env.logger()); err != nil {
		t.Fatalf("RecoverStartup 失败: %v", err)
	}

	// 进程存活断言（queryProcInfo 零句柄滞留形态——procAlive 滞留句柄此处无害
	// 但一致性起见统一走探测面）。
	if _, alive := queryProcInfo(foreignPid); !alive {
		t.Fatal("身份不符的外来进程不得被清扫误杀")
	}
	logged := env.logBuf.String()
	if !strings.Contains(logged, "skipped 清扫") {
		t.Fatalf("身份不符应留 skipped 清扫日志，日志:\n%s", logged)
	}
	after, err := env.st.GetKeeperRunByID(row.ID)
	if err != nil {
		t.Fatalf("读行失败: %v", err)
	}
	if after.State != store.KeeperRunQueued {
		t.Fatalf("跳过清扫后仍应重排队 queued，got %s", after.State)
	}
}

// TestStartupSweepSkipsForeignPidCreatedAfterStarted 清扫防误杀晚形态断言（P1-5
// 补形——既有防误杀用例只有「外来进程早于 started_at」早形态：started_at 未来 1h
// 夹具取严格序，晚形态在只有下界的旧时刻判定下恰好绕开误杀）：登记 pid 指向
// 创建时刻晚于 started_at 的活进程 → skipped 清扫留痕不杀+进程存活+行重排队。
// 路径归属：Windows 单通道=pid 仍活一律 skipped（自家遗留树已被 Job 整树灭，
// 重启时 pid 活必非自家树，单通道只会假阳）；Unix 双通道=创建时刻晚于 started_at
// +上界容差出双边窗 skip（本测外来桩命令行与坐标特征零交集，Unix 上经命令行
// 通道不符同样收敛 skipped；双通道双边窗的判定形态另由 TestIdentityMatchesAndSemantics
// 单元级断言钉住——Windows 实跑无 /proc 命令行面不可直测）。
func TestStartupSweepSkipsForeignPidCreatedAfterStarted(t *testing.T) {
	env := newRoundEnv(t, roundEnvOpts{})
	coord := env.targets[0]
	baseline := int64(1)

	// 外来活进程：sleeper 桩，pid 文件落独立 temp 目录（命令行路径与坐标 cwd/
	// DATA 目录特征零交集）。
	stubDir := t.TempDir()
	pf := filepath.Join(stubDir, "foreign-late.pid")
	foreignTree, err := startTree(treeStubArgs("sleeper", pf, ""), stubDir, nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("startTree 失败: %v", err)
	}
	t.Cleanup(func() { _ = foreignTree.KillTree(); _, _ = foreignTree.Wait(); foreignTree.Release() })
	foreignPid, err := strconv.Atoi(string(waitForFile(t, pf)))
	if err != nil {
		t.Fatalf("外来 pid 解析失败: %v", err)
	}
	foreignCreated := captureProcCreated(foreignPid)
	if foreignCreated.IsZero() {
		t.Fatalf("外来进程 %d 创建时刻不可探测——晚形态夹具失去前提", foreignPid)
	}

	row, err := env.st.InsertKeeperRun(store.KeeperRunInput{
		Project: coord.Project, ColumnCode: coord.Column, Session: coord.Session, Role: coord.Role,
		EventSeq: 42, BaselineSeq: &baseline,
		MessageSeqs: []store.SeqClass{{Seq: 2, Class: store.SeqClassRunnable}},
	})
	if err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if err := env.st.MarkKeeperRunRunning(row.ID, int64(foreignPid)); err != nil {
		t.Fatalf("running 迁移失败: %v", err)
	}
	// fixture：started_at 预置为外来进程创建时刻之前（创建−5s 留秒级粒度裕量）——
	// 晚形态核心：进程创建时刻晚于登记行 started_at。
	startedAt := foreignCreated.Add(-5 * time.Second).UTC().Format(isoLayout)
	if _, err := env.st.DB.Exec(`UPDATE keeper_runs SET started_at = ? WHERE id = ?`, startedAt, row.ID); err != nil {
		t.Fatalf("预置 started_at 失败: %v", err)
	}

	if err := RecoverStartup(env.cfg, env.st, env.logger()); err != nil {
		t.Fatalf("RecoverStartup 失败: %v", err)
	}

	// 晚形态必 skipped：进程存活+留痕+行重排队。
	if _, alive := queryProcInfo(foreignPid); !alive {
		t.Fatal("创建时刻晚于 started_at 的外来进程不得被清扫误杀")
	}
	logged := env.logBuf.String()
	if !strings.Contains(logged, "skipped 清扫") {
		t.Fatalf("晚形态应留 skipped 清扫日志，日志:\n%s", logged)
	}
	after, err := env.st.GetKeeperRunByID(row.ID)
	if err != nil {
		t.Fatalf("读行失败: %v", err)
	}
	if after.State != store.KeeperRunQueued {
		t.Fatalf("跳过清扫后仍应重排队 queued，got %s", after.State)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// R5.5 优雅停机
// ─────────────────────────────────────────────────────────────────────────────

// TestGracefulShutdownKillAndRequeue（AC6）：在途回合（gated 桩可控驻留）+停机→
// 杀树（进程消失）+running→queued（非 failed——基础设施中断不入失败分类）+
// st.Close 零噪声（排空竞态收敛实证）+停机后 Dispatch 零复活（不产生新回合）。
func TestGracefulShutdownKillAndRequeue(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "gated",
		targets:     []KeeperTarget{c},
		preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)}, // 基线=1：seq 2 可跑
	})
	coord := env.targets[0]
	env.srv.seed(roundMsg{Seq: 2, Body: "停机中断消息"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := NewHitHandler(env.cfg, env.st, HandlerOpts{
		Context: ctx, HTTPClient: env.srv.srv.Client(), Logger: env.logger(),
	})
	hits := []WatchHit{{Seq: 2, Level: "normal", Kind: "direct", TargetRole: coord.Role}}
	if err := h.HandleHit(coord, hits, 2); err != nil {
		t.Fatalf("HandleHit 失败: %v", err)
	}
	row := env.lastRunRow(coord)
	row = env.waitForRunState(row.ID, store.KeeperRunRunning)
	pid := int(row.PID)
	if pid <= 0 {
		t.Fatalf("running 行应带树根 pid，got %d", pid)
	}
	created := captureProcCreated(pid) // pid 复用判灭基线（全仓并发进程风暴形态）

	cancel() // SIGTERM/SIGINT 同款语义
	h.Shutdown()

	after, err := env.st.GetKeeperRunByID(row.ID)
	if err != nil {
		t.Fatalf("读行失败: %v", err)
	}
	if after.State != store.KeeperRunQueued {
		t.Fatalf("停机在途回合应标 queued 重启续跑（非 failed），got %s fail=%q", after.State, after.FailReason)
	}
	if after.CliSessionID != "" || after.PID != 0 {
		t.Fatalf("停机重排队行 cli_session_id 恒空+pid 清零: id=%q pid=%d", after.CliSessionID, after.PID)
	}
	waitForProcGoneSince(t, pid, created)

	// 停机后 Dispatch 零复活（关库前核验——停机位拦截，不产生新回合；观察窗
	// 500ms 抗全仓并发抢核）。
	h.Dispatch()
	time.Sleep(500 * time.Millisecond)
	final, err := env.st.GetKeeperRunByID(row.ID)
	if err != nil {
		t.Fatalf("读行失败: %v", err)
	}
	if final.State != store.KeeperRunQueued {
		t.Fatalf("停机后 Dispatch 不得复活回合，got %s", final.State)
	}

	// st.Close 零噪声（R5.5 退出窗竞态收敛实证——Shutdown 已排空全部在途收尾）。
	if err := env.st.Close(); err != nil {
		t.Fatalf("st.Close 失败: %v", err)
	}
	if strings.Contains(env.logBuf.String(), "database is closed") {
		t.Fatalf("停机序列应零 database is closed 噪声，日志:\n%s", env.logBuf.String())
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// R5.1 起跑前失败分类锚（spawn 失败/cwd 丢失/可执行文件不存在）
// ─────────────────────────────────────────────────────────────────────────────

// TestFailPreSpawnClasses R5.1 失败分类锚补形：cwd 丢失/可执行文件不存在/
// spawn 失败（prompt 落档失败同分类桶）→failed 对应分类+未起跑不变量
// （started_at/pid 恒空）+失败留痕不自动重试（零新登记零再起跑）。
// 非零退出/stdout 空/parse 三类已由 spawn_test.go TestFailureClasses 覆盖。
func TestFailPreSpawnClasses(t *testing.T) {
	base := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	cases := []struct {
		name     string
		mutate   func(t *testing.T, env *roundEnv)
		wantFail string
	}{
		{
			name: "cwd丢失",
			mutate: func(t *testing.T, env *roundEnv) {
				env.cfg.Targets[0].Cwd = filepath.Join(t.TempDir(), "gone-ws") // 不存在目录
			},
			wantFail: FailCwdMissing,
		},
		{
			name: "可执行文件不存在",
			mutate: func(t *testing.T, env *roundEnv) {
				env.cfg.CommandTemplate = filepath.Join(t.TempDir(), "no-such-exe") +
					" -test.run TestRoundStubEntry -- --mode=ok --message {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}}"
			},
			wantFail: FailExecMissing,
		},
		{
			name: "spawn失败",
			mutate: func(t *testing.T, env *roundEnv) {
				// prompt 落档位预置同名目录→WriteFile 失败→failed(spawn 失败)。
				if err := os.MkdirAll(filepath.Join(env.coordDataDir(env.targets[0]), "prompt-2.md"), 0o755); err != nil {
					t.Fatalf("预置 prompt 同名目录失败: %v", err)
				}
			},
			wantFail: FailSpawn,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := base
			env := newRoundEnv(t, roundEnvOpts{
				mode:        "ok",
				targets:     []KeeperTarget{c},
				preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)},
			})
			tc.mutate(t, env)
			env.srv.seed(roundMsg{Seq: 2, Body: "起跑前失败消息"})
			env.hit(env.targets[0], 2)
			row := env.lastRunRow(env.targets[0])
			row = env.waitForRunState(row.ID, "failed")

			if row.FailReason != tc.wantFail {
				t.Fatalf("失败分类应 %q，got %q", tc.wantFail, row.FailReason)
			}
			if row.PID != 0 || row.StartedAt != "" {
				t.Fatalf("起跑前失败行不应带起跑痕迹: pid=%d started_at=%q", row.PID, row.StartedAt)
			}
			// 不自动重试：观察窗内登记行数不增长（preRegister 基线锚行除外；
			// 观察窗 500ms 抗全仓并发抢核）。
			time.Sleep(500 * time.Millisecond)
			rows := env.runRows(env.targets[0])
			if len(rows) != 2 { // 预置基线锚行+本失败行，零新登记
				t.Fatalf("失败回合不应自动重试（零新登记），got %d 行", len(rows))
			}
		})
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 清扫身份核验 AND 双通道语义（R5.4① 总控修订笔，M-44 后续增量）
// ─────────────────────────────────────────────────────────────────────────────

// TestIdentityMatchesAndSemantics 身份核验语义单元测（合成 procInfo 直调——
// 绕开平台探测面差异，Windows 实跑亦可全覆盖双通道形态）：双通道（Unix）=命令行
// 含 cwd/DATA 特征 且 创建时刻落双边窗 [started_at−容差, started_at+上界小容差]
// 才相符（杀整树）；任一不符 → 不符（skipped 清扫留痕不杀）。修订前 OR 形态在
// 「cmdline 不符+时刻相符」（pid 复用形态）与「cmdline 相符+时刻不符」（陈旧登记
// 形态）两例误判 true——前次红步锚；P1-5 修订前时刻通道只有下界，创建时刻晚于
// started_at 的 pid 复用形态（机器重启全进程晚于 started_at）恰好绕开误杀——
// 上界出窗 skip 与单通道一律不杀为本批红步锚。
func TestIdentityMatchesAndSemantics(t *testing.T) {
	const cwd = "/work/demo"
	const dataDir = "/data/keeper/proj1/col1/s1"
	const startedAt = "2026-12-11T12:00:00Z"
	createdOK := time.Date(2026, 12, 11, 11, 59, 30, 0, time.UTC)    // started−30s：落容差窗
	createdStale := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)   // started−1h：早于下界出窗
	createdLateOK := time.Date(2026, 12, 11, 12, 0, 30, 0, time.UTC) // started+30s：晚于 started_at 落上界窗内
	createdLate := time.Date(2026, 12, 11, 12, 3, 0, 0, time.UTC)    // started+3min：晚于上界出窗（pid 复用晚形态）
	run := store.KeeperRun{StartedAt: startedAt}
	cmdlineMatch := "exec -p m --cwd " + cwd + " --pid-file " + dataDir + "/root.pid"
	cmdlineMiss := "exec -p m --pid-file /other/place.pid"

	cases := []struct {
		name       string
		cmdline    string
		created    time.Time
		dualChipOn bool // 命令行通道可用面（Unix 双通道/Windows 单通道）
		want       bool
	}{
		{"双通道_命令行相符_时刻相符_杀", cmdlineMatch, createdOK, true, true},
		{"双通道_命令行相符_时刻早于下界_skip", cmdlineMatch, createdStale, true, false},
		{"双通道_命令行相符_时刻晚于上界_skip", cmdlineMatch, createdLate, true, false},
		{"双通道_命令行相符_时刻略晚落上界窗内_杀", cmdlineMatch, createdLateOK, true, true},
		{"双通道_命令行不符_时刻相符_skip", cmdlineMiss, createdOK, true, false},
		{"双通道_双不符_skip", cmdlineMiss, createdStale, true, false},
		{"双通道_特征缺cwd_有DATA特征相符", "--pid-file " + dataDir + "/g.pid", createdOK, true, true},
		// 单通道（Windows）：pid 仍活=一律 skipped 不杀——自家遗留树已被 Job 整树灭
		// （R5.3 KILL_ON_JOB_CLOSE），重启时 pid 活必非自家树，单通道时刻单判只会假阳。
		{"单通道_时刻相符_不杀", "", createdOK, false, false},
		{"单通道_时刻晚于上界_不杀", "", createdLate, false, false},
		{"单通道_时刻不符_skip", "", createdStale, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			old := procSweepCmdlineChannel
			procSweepCmdlineChannel = tc.dualChipOn
			t.Cleanup(func() { procSweepCmdlineChannel = old })
			got := identityMatches(run, procInfo{cmdline: tc.cmdline, createdAt: tc.created}, cwd, dataDir)
			if got != tc.want {
				t.Fatalf("identityMatches(cmdline=%q created=%v dual=%v)=%v, want %v",
					tc.cmdline, tc.created, tc.dualChipOn, got, tc.want)
			}
		})
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 测试观测面补充
// ─────────────────────────────────────────────────────────────────────────────

// logger roundEnv 观测面补充：roundEnv 结构只落 logBuf——测试自建 logger 时经
// 本 helper 生成同缓冲 logger（脱敏层测试/回收测试共用）。
func (e *roundEnv) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(e.logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}
