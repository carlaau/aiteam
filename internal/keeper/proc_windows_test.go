//go:build windows

// proc_windows_test.go —— Windows 树实现回归锚（b1-T7 E2E 实测缺陷修复）：
// 句柄继承链泄漏锚。缺陷机制（b1-T7 E2E B 轮三方互证实测）：startImpl 起跑前置
// 的 stdoutW/stderrW 继承标志在 CreateProcess 后未从父侧副本清除——keeper 后续
// 任何 spawn（watch 子哨兵 tick 级探测/驻留代挂）经 bInheritHandles=true 继承链
// 复制持有在途回合的管道写端；回合退出后 wait() 关父侧写端仍有活副本在外，
// io.Copy 永不 EOF→copyWG.Wait() 挂死→executeRun 卡死（登记行永停 running、
// run 时限杀树分支永不执行）。
//
// 回归锚形态（机制直锚）：树 A（exitfast 桩，立即退 0）先起跑→A 的父侧写端在
// Wait 前恒开在测试进程内→起跑树 B（cmd /c ping，自活 ~5s）——修复前 B 经继承
// 链拿到 A 的写端副本，Wait(A) 阻塞至 B 退出（≥5s）；修复后 Wait(A) 即时返回
// （<2s）且 B 仍活（证明返回不因 B 终结）。B 自带存活上限，测试零悬挂风险。
//
// b3 审查修复批 T2 新增两锚：
//   - P1-2（TestProcTreeKillTreeTerminatesDescendantsAfterRootExit）：根已退+
//     后代持 stdio 写端形态——修复前 killTree 查根已死即短路零动作，Job 不灭、
//     后代持写端 EOF 不至、Wait 挂死（run 时限杀树失效，spawn.go 时限分支
//     `res = <-waitCh` 无界阻塞）；锚断言 KillTree 后 Wait 时限内返回且后代
//     随 Job 终止消失。
//   - P1-3（TestProcTreeConcurrentSpawnNoWriteEndLeakBetweenTrees）：并发
//     spawn 窗口——两 goroutine 屏障同步同时 startTree，断言先起跑树的 Wait
//     不被后起跑树拖住（互斥在位后跨树写端复制零发生；红态命中为毫秒级时序
//     竞窗，按裁定以机制断言形态登记）。
package keeper

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// ─────────────────────────────────────────────────────────────────────────────
// P1-2 桩（re-exec 分流入口，机制同 proc_test.go TestProcTreeStubEntry——独立
// 入口落本文件，保持 T2 文件白名单不触碰 proc_test.go）
// ─────────────────────────────────────────────────────────────────────────────

// TestProcTreeHoldIOStubEntry 「根已退+后代持写端」形态桩：spawn 后台孙进程持有
// 本进程 stdout（=树根管道写端）后自身立即退 0——孙进程留在 Job 内持续持写端
// （ping 自活 ~29s 自带存活上限，测试零悬挂风险）。正常 go test 运行（os.Args
// 无 --mode=）时 Skip。
func TestProcTreeHoldIOStubEntry(t *testing.T) {
	mode, args := roundStubMode()
	if mode == "" {
		t.Skip("P1-2 树桩入口：仅经 re-exec（--mode=）形态运行")
	}
	switch mode {
	case "holdio":
		gcf := roundArgValue(args, "gc-pid-file")
		gc := exec.Command("ping", "-n", "30", "-w", "1000", "127.0.0.1")
		gc.Stdout = os.Stdout // 孙进程持本进程 stdout=树根管道写端（P1-2 泄漏载体）
		if err := gc.Start(); err != nil {
			os.Exit(3)
		}
		if gcf != "" { // 孙进程 pid 落档（测试观测面）
			_ = os.WriteFile(gcf, []byte(strconv.Itoa(gc.Process.Pid)), 0o644)
		}
		os.Exit(0) // 根立即退出：后代存活持写端——P1-2 形态成立
	}
	os.Exit(1) // 未知模式（测试断言该形态不出现）
}

// treeHoldIOStubArgs P1-2 桩命令行。
func treeHoldIOStubArgs(gcPidFile string) []string {
	args := []string{mustTestBin(), "-test.run", "TestProcTreeHoldIOStubEntry", "--", "--mode=holdio"}
	if gcPidFile != "" {
		args = append(args, "--gc-pid-file", gcPidFile)
	}
	return args
}

// TestProcTreeKillTreeTerminatesDescendantsAfterRootExit（P1-2 回归锚）：树根
// （holdio 桩）派生持 stdio 写端的后台孙进程后立即退出→KillTree→Wait 必须在
// 时限内返回。修复前：killTree 查根已死即短路返回零动作——TerminateJobObject
// 不执行、Job 不灭、孙进程持写端、wait 的 copyWG.Wait 无界挂死。修复后：以
// Job 句柄未释放（i.job!=0）为闸无条件灭 Job——孙进程随 Job 终止、写端闭合、
// EOF 收敛。
func TestProcTreeKillTreeTerminatesDescendantsAfterRootExit(t *testing.T) {
	dir := t.TempDir()
	gcf := filepath.Join(dir, "gc.pid")
	tree, err := startTree(treeHoldIOStubArgs(gcf), dir, nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("startTree 失败: %v", err)
	}
	defer tree.Release()

	gcPid, err := strconv.Atoi(string(waitForFile(t, gcf)))
	if err != nil {
		t.Fatalf("孙 pid 解析失败: %v", err)
	}
	// 等树根真退出（P1-2 形态前提：根已退、后代尚持写端）。
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, alive := queryProcInfo(tree.Pid()); !alive {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, alive := queryProcInfo(tree.Pid()); alive {
		t.Fatalf("树根 %d 应已退出（桩形态未成立）", tree.Pid())
	}
	if _, alive := queryProcInfo(gcPid); !alive {
		t.Fatalf("孙进程 %d 应存活（泄漏载体未成立——形态失真）", gcPid)
	}

	if err := tree.KillTree(); err != nil {
		t.Fatalf("KillTree 失败: %v", err)
	}
	waitDone := make(chan struct{})
	go func() { _, _ = tree.Wait(); close(waitDone) }()
	select {
	case <-waitDone: // 绿：Job 灭→孙灭→写端闭→EOF 收敛
	case <-time.After(10 * time.Second):
		_ = tree.KillTree()
		tree.Release() // 红态兜底收敛：Job 闭→KILL_ON_JOB_CLOSE 灭孙→写端闭→EOF
		<-waitDone
		t.Fatalf("P1-2 复现：根已退+孙进程 %d 持写端形态下 KillTree 后 Wait 挂起 >10s（Job 未灭、EOF 不至）", gcPid)
	}
	// 机制实证：孙进程应随 Job 终止消失（而非靠存活上限自然灭）。
	gcDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(gcDeadline) {
		if _, alive := queryProcInfo(gcPid); !alive {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, alive := queryProcInfo(gcPid); alive {
		t.Fatalf("孙进程 %d 在 Wait 返回后仍未消亡——Job 终止未实证", gcPid)
	}
}

// TestProcTreeConcurrentSpawnNoWriteEndLeakBetweenTrees（P1-3 机制锚）：两
// goroutine 屏障同步同时 startTree——树 F=exitfast（立即退 0）、树 S=ping（自活
// ~5s 自灭）。断言 Wait(F) <2s 返回、退出码 0 且 S 仍活（返回不因 S 终结）。
// 修复（临界区包级互斥）后：后起树的 CreateProcess 不可能落在先起树的「置继承
// 标志→清继承标志」窗口内——跨树写端复制零发生，Wait(F) 恒即时。修复前：后起
// 树 CreateProcess 落窗则持先起树写端副本→Wait(F) 被拖至 S 终结（~5s）。红态
// 命中为毫秒级时序竞窗（不稳定），按任务裁定以机制断言形态登记——锚钉住互斥
// 在位后的确定性形态，红态事实由代码审查口径承担（startImpl 置位/CreateProcess/
// 清除三段间无互斥）。
func TestProcTreeConcurrentSpawnNoWriteEndLeakBetweenTrees(t *testing.T) {
	dir := t.TempDir()
	const rounds = 8 // 多轮提升红态竞窗命中面；绿态每轮百毫秒级
	for round := 0; round < rounds; round++ {
		var (
			treeF, treeS *ProcTree
			errF, errS   error
		)
		barrier := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-barrier
			treeF, errF = startTree(treeStubArgs("exitfast", "", ""), dir, nil, io.Discard, io.Discard)
		}()
		go func() {
			defer wg.Done()
			<-barrier
			treeS, errS = startTree([]string{"cmd", "/c", "ping", "-n", "6", "-w", "1000", "127.0.0.1"}, dir, nil, io.Discard, io.Discard)
		}()
		close(barrier)
		wg.Wait()
		if errF != nil {
			t.Fatalf("第 %d 轮 startTree F 失败: %v", round, errF)
		}
		if errS != nil {
			t.Fatalf("第 %d 轮 startTree S 失败: %v", round, errS)
		}

		start := time.Now()
		waitDone := make(chan struct{})
		var codeF int
		go func() { codeF, _ = treeF.Wait(); close(waitDone) }()
		select {
		case <-waitDone:
			if codeF != 0 {
				t.Fatalf("第 %d 轮 Wait(F) 退出码 %d，want 0", round, codeF)
			}
			if _, alive := queryProcInfo(treeS.Pid()); !alive {
				t.Fatalf("第 %d 轮 Wait(F) 返回时 S 已终结——锚失效（S 应仍活 ~5s）", round)
			}
			if elapsed := time.Since(start); elapsed >= 2*time.Second {
				t.Fatalf("第 %d 轮 P1-3 复现：并发 spawn 写端跨树复制，Wait(F) 拖住 %v（≥2s）", round, elapsed)
			}
		case <-time.After(2 * time.Second):
			_ = treeS.KillTree() // S 根活——KillTree 生效：S 灭→写端副本闭→Wait(F) 收敛
			<-waitDone
			t.Fatalf("第 %d 轮 P1-3 复现：并发 spawn 后 Wait(F) 挂起 >2s（S 持 F 写端副本、EOF 不至）", round)
		}
		// 收尾：S 终结回收+F 句柄释放。
		_ = treeS.KillTree()
		_, _ = treeS.Wait()
		treeS.Release()
		treeF.Release()
	}
}
