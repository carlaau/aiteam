// proc.go —— 进程树归属与杀树+启动回收（b1-spec R5.2~R5.6/AC6，M-44，T5）。
//
// 文件族分工（照 lock.go 平台拆分同构形态）：
//   - proc.go（本文件）：树柄编排面（startTree/ProcTree——kill/ wait/release
//     统一接口）、启动回收三步序（RecoverStartup）、清扫身份核验、中断续跑
//     迁移（requeueInterruptedRun）；
//   - proc_windows.go：Job Object 归组（CREATE_SUSPENDED 起跑→归组→恢复）+
//     TerminateJobObject 树杀+工具链快照遍历+GetProcessTimes 身份探测；
//   - proc_unix.go：setpgid 进程组归组+负 pgid 树杀+/proc 身份探测。
//
// 契约要点（spec 锚）：
//   - R5.3 进程树归属：watch 子进程与回合子进程同归 keeper 归组面——keeper 死
//     整树灭（Windows=每树一 Job+KILL_ON_JOB_CLOSE 兜底；Unix=进程组逃逸面由
//     R5.4① 启动清扫兜底）。归组时序=挂起起跑→归组→恢复（防归组窗口期孙进程
//     逃逸；Unix setpgid 落在 fork 后 exec 前=同族零窗口语义）；
//   - R5.4 启动回收三步序（主环启动前执行）：①清扫遗留进程树（清扫前核身份，
//     AND 双通道口径：命令行含该坐标 cwd/DATA 目录特征 且 创建时刻落登记行
//     started_at 双边容差窗 [−下界容差, +上界小容差]，双相符才杀；任一不符
//     skipped 清扫留痕不杀——防陈旧 pid 复用/陈旧登记顶替/重启后晚创建 pid 复用
//     误杀形态；Windows 无命令行探测面=pid 仍活一律 skipped 不杀——自家遗留树
//     已被 Job 整树灭，重启时 pid 活必非自家树，单通道只会假阳，清扫为 Unix
//     逃逸兜底）②running→queued（保留
//     queued_at 序；cli_session_id 恒空——该列只在回合退出解析 stdout 时落表，
//     中断回合从未走到解析；续跑=同 prompt 重起靠位点幂等去重非 --resume）
//     ③进巡检环+Dispatch 唤醒（调用方消费，见 cli/keeper.go）；
//   - R5.6 前提：调用方属主单例进程且无在途环——由 keeper 私有进程锁（lock.go
//     AcquireKeeperLock，T3）保证；本文件函数只应被锁后启动链调用；
//   - R5.2/R5.5 中断续跑语义：基础设施中断 running→queued（非失败分类），
//     失败分类（R5.1）恒为回合自身失败专用。
package keeper

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"time"

	"aiteam/internal/store"
)

// procSweepStartTolerance 清扫身份核验的启动时刻容差（双边窗下界）：登记行
// started_at 落表晚于子进程真实创建时刻（spawn→MarkKeeperRunRunning 间隙，秒级
// 粒度），「创建时刻不早于 started_at−容差」放容差窗口防把自家遗留树误判为无关
// 进程而漏清扫。包级变量=测试注入面（测试不覆写——防误杀测试以 started_at 未来
// 时刻取严格序）。
var procSweepStartTolerance = time.Minute

// procSweepCreatedUpperTolerance 清扫身份核验双边窗上界小容差（P1-5）：自家遗留
// 树的创建时刻恒先于 started_at 落表时刻（spawn 先于 running 迁移），上界只须
// 覆盖 started_at 秒级粒度文本截断的时序余量，取 2 分钟量级留裕；创建时刻晚于
// started_at+上界的活进程必非自家树（典型形态=机器重启后 pid 复用——全系统进程
// 创建时刻均晚于上次登记的 started_at），出窗即 skipped 不杀。真零值日期序：
// 与 procSweepStartTolerance 同为包级变量=测试注入面（测试不覆写）。
var procSweepCreatedUpperTolerance = 2 * time.Minute

// procSweepCmdlineChannel 命令行通道可用性开关（R5.4① AND 双通道——总控
// seq=1613 裁定）：Unix=true（/proc 命令行可读——cmdline 特征+启动时刻双通道
// AND 核验）；Windows=false（PEB 命令行内存面超 x/sys 零依赖红线不读取——仅
// 启动时刻单通道单判，已知限制照实登记，见 identityMatches 头注）。变量本体
// 声明在 proc.go，赋值由平台文件各自落（proc_unix.go/proc_windows.go init）；
// 包级变量=测试注入面（单测覆写开关模拟双/单通道两形态）。
var procSweepCmdlineChannel bool

// ─────────────────────────────────────────────────────────────────────────────
// 树柄（ProcTree）：归组后子进程树的统一操作面（平台实现见 proc_windows.go /
// proc_unix.go）
// ─────────────────────────────────────────────────────────────────────────────

// ProcTree 归组后的子进程树柄：pid=树根 pid（登记表 pid 列语义载体——R2/R5.3），
// 树杀=整树（KillTree），等待=根进程退出+管道排空（Wait），句柄释放幂等（Release）。
type ProcTree struct {
	pid  int
	impl *procImpl
}

// startTree 归组起跑子进程树（R5.3）：argv 参数数组直接 exec（等价 shell:false，
// R4.4 同语义）；dir=工作目录（空=继承）；env=环境（nil=继承父环境）；stdout/
// stderr=树根进程的输出汇点（Wait 返回前排空完毕）。Windows=CREATE_SUSPENDED
// 起跑→AssignProcessToJobObject→ResumeThread；Unix=setpgid。
func startTree(argv []string, dir string, env []string, stdout, stderr io.Writer) (*ProcTree, error) {
	impl, err := startImpl(argv, dir, env, stdout, stderr)
	if err != nil {
		return nil, err
	}
	pid := impl.procPid()
	return &ProcTree{pid: pid, impl: impl}, nil
}

// killTreeByRoot 按树根 pid 杀整树（清扫面——树柄不在手时的遗留树形态；平台
// 实现见 proc_windows.go/proc_unix.go）。
func killTreeByRoot(root int) error { return killTreeByRootImpl(root) }

// Pid 树根 pid。
func (t *ProcTree) Pid() int { return t.pid }

// KillTree 杀整树（R5.3）：Windows=TerminateJobObject（Job 全员含孙进程）；Unix=
// 负 pgid 组杀。树已死为幂等零动作。
func (t *ProcTree) KillTree() error { return t.impl.killTree() }

// Wait 等待树根进程退出并排空输出管道；返回退出码（err=等待系统面失败，退出码
// 语义缺失按 -1 返回——调用方归非零退出分支）。
func (t *ProcTree) Wait() (int, error) { return t.impl.wait() }

// Release 释放归组/句柄资源（幂等）：Windows=Job 句柄关闭（KILL_ON_JOB_CLOSE
// 兜底灭残留）；Unix=零动作。
func (t *ProcTree) Release() { t.impl.release() }

// procWaitResult 树等待结果：code=退出码（-1=系统面失败）；err=非零退出的
// exec 同文形态（「exit status N」，日志留痕面）或等待系统面失败。
type procWaitResult struct {
	code int
	err  error
}

// procInfo 进程身份探测结果（清扫核验面，平台实现见 proc_windows.go/proc_unix.go）。
type procInfo struct {
	cmdline   string    // 命令行全文（Windows 侧不读取——恒空，见 proc_windows.go 头注）
	createdAt time.Time // 进程创建时刻（零值=不可读——该通道判定降级为不符）
}

// ─────────────────────────────────────────────────────────────────────────────
// 启动回收三步序（R5.4；R5.6 前提=进程锁后启动链调用）
// ─────────────────────────────────────────────────────────────────────────────

// RecoverStartup 启动回收（主环启动前执行；前提 R5.6：调用方属主单例进程且无
// 在途环——keeper 私有进程锁 AcquireKeeperLock 已保证，双实例不存在并发回收）：
// ①逐 running 行清扫遗留进程树（核身份后杀整树；不符 skipped 清扫留痕不杀）
// ②running→queued（保留 queued_at 序；cli_session_id 恒空不变量）③调用方进
// 巡检环+Dispatch 唤醒续跑消费（cli/keeper.go 装配面）。逐行失败只记日志不阻断
// （单行卡死不拖垮整实例——清扫/迁移均为尽力面，登记行真值不受影响）。
func RecoverStartup(cfg *KeeperConfig, st *store.Store, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	runs, err := st.ListRunningRuns()
	if err != nil {
		return fmt.Errorf("启动回收：查 running 登记行失败: %w", err)
	}
	if len(runs) == 0 {
		logger.Info("启动回收：无 running 在途登记行——零清扫零迁移")
		return nil
	}
	killed, skipped, dead := 0, 0, 0
	for _, run := range runs {
		cwd, dataDir := sweepFeatureDirs(cfg, run)
		if run.PID > 0 {
			info, alive := queryProcInfo(int(run.PID))
			switch {
			case !alive:
				dead++
				logger.Info("启动回收：登记 pid 进程已消亡——零清扫动作",
					"run_id", run.ID, "pid", run.PID,
					"project", run.Project, "column", run.ColumnCode)
			case identityMatches(run, info, cwd, dataDir):
				if err := killTreeByRoot(int(run.PID)); err != nil {
					logger.Error("启动回收：遗留进程树清扫失败（照常重排队——树根身份已核验）",
						"run_id", run.ID, "pid", run.PID, "err", err)
				} else {
					killed++
					logger.Warn("启动回收：遗留进程树已清扫（身份核验通过杀整树）",
						"run_id", run.ID, "pid", run.PID,
						"project", run.Project, "column", run.ColumnCode)
				}
				waitForProcExit(int(run.PID), 3*time.Second)
			default:
				skipped++
				logger.Warn("启动回收：登记 pid 身份不符——skipped 清扫（防陈旧 pid 复用误杀，不杀）",
					"run_id", run.ID, "pid", run.PID,
					"cmdline", truncateDiag(info.cmdline),
					"created", info.createdAt.Format(isoLayout))
			}
		}
		if err := requeueInterruptedRun(st, run.ID); err != nil {
			logger.Error("启动回收：running→queued 迁移失败", "run_id", run.ID, "err", err)
		}
	}
	logger.Info("启动回收完成", "running", len(runs),
		"killed_trees", killed, "skipped_identity", skipped, "pid_dead", dead)
	return nil
}

// sweepFeatureDirs 该登记行的身份特征目录（坐标 cwd+DATA 目录——命令行特征匹配
// 面）；坐标不在现行管辖清单（配置已改）时双空=命令行通道无特征可比对（双通道
// 形态恒不符→skipped 不杀；单通道形态本就一律不杀）。
func sweepFeatureDirs(cfg *KeeperConfig, run store.KeeperRun) (cwd, dataDir string) {
	for _, t := range cfg.Targets {
		if t.Project == run.Project && t.Column == run.ColumnCode &&
			t.Session == run.Session && t.Role == run.Role {
			data, _ := coordinateDirs(cfg, t)
			return t.Cwd, data
		}
	}
	return "", ""
}

// identityMatches 清扫身份核验（R5.4① AND 双通道口径——总控 seq=1613 修订笔；
// P1-5 修订：时刻通道双边窗+Windows 单通道杀路径退役）。命令行通道可用
// （procSweepCmdlineChannel=true，Unix /proc 面）=「进程命令行含该坐标 cwd 或
// DATA 目录特征（路径大小写不敏感面随平台折叠）且 进程创建时刻落双边窗
// [started_at−下界容差, started_at+上界小容差]（下界容差覆盖 spawn→started_at
// 落表间隙；自家遗留树创建恒先于 started_at 落表，上界只须覆盖秒级粒度截断余量
// ——晚于上界的 pid 活进程必非自家树）」双相符才判杀；任一不符=false（skipped
// 清扫留痕不杀——同时防「陈旧 pid 被无关进程复用」「陈旧登记行被新进程顶替」
// 与「机器重启后 pid 复用给晚创建进程」三误杀形态）。命令行通道不可用（Windows
// ——PEB 命令行内存面超 x/sys 零依赖红线，procInfo.cmdline 恒空不读取）=pid 仍
// 活一律 false 即 skipped 不杀（本函数只在登记 pid 存活时被调及）：自家遗留树已
// 被 R5.3 Job Object keeper 死整树灭兜底，重启时 pid 活必非自家树，时刻单判只会
// 假阳——单通道杀路径整体退役，Windows 清扫面只保留重排队续跑动线。
func identityMatches(run store.KeeperRun, info procInfo, cwd, dataDir string) bool {
	if !procSweepCmdlineChannel {
		return false // 单通道形态（Windows）：pid 仍活=一律 skipped 不杀（Job 整树灭兜底下只会假阳）
	}
	started, err := time.Parse(isoLayout, run.StartedAt)
	timeOK := err == nil && !started.IsZero() && !info.createdAt.IsZero() &&
		!info.createdAt.Before(started.Add(-procSweepStartTolerance)) &&
		!info.createdAt.After(started.Add(procSweepCreatedUpperTolerance))
	if !timeOK {
		return false // 时刻通道不符（或不可判）——不杀
	}
	// 双通道形态：时刻双边窗相符之上再核命令行特征（AND——特征不符不杀）。
	hay, needles := info.cmdline, []string{cwd, dataDir}
	if runtime.GOOS == "windows" {
		hay = strings.ToLower(hay)
		for i, n := range needles {
			needles[i] = strings.ToLower(n)
		}
	}
	for _, feat := range needles {
		if feat != "" && strings.Contains(hay, feat) {
			return true
		}
	}
	return false
}

// waitForProcExit 轮询等进程消失（清扫收尾——杀非原子生效，短窗内消散）。
func waitForProcExit(pid int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, alive := queryProcInfo(pid); !alive {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 中断续跑迁移（R5.2/R5.4②/R5.5 共用）
// ─────────────────────────────────────────────────────────────────────────────

// requeueInterruptedRun running→queued 中断续跑迁移：pid 清零（pid 列
// 语义=活树根）、started_at 清空（queued 行无起跑时刻不变量——续跑重置，频控
// 计数不双计）、queued_at 原样保留（排队序保留，R5.4②）、cli_session_id 不触碰
// （恒空不变量由「只在回合退出解析 stdout 时落表」保证，中断回合从未解析）。
// 终态守卫同构 store.markKeeperRun（WHERE state='running'，RowsAffected 判定）。
//
// 红线备案：T5 任务红线 store 包零触碰，迁移 SQL 暂落 keeper 侧（守卫形态与
// markKeeperRun 同构）；收编 store 层（RequeueKeeperRun* 形态）归 b2 联动。
func requeueInterruptedRun(st *store.Store, id int64) error {
	res, err := st.DB.Exec(
		`UPDATE keeper_runs SET state = 'queued', pid = 0, started_at = ''
		 WHERE id = ? AND state = 'running'`, id)
	if err != nil {
		return fmt.Errorf("store: 中断续跑迁移 keeper 回合 id=%d 失败: %w", id, err)
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		return nil
	}
	var state string
	err = st.DB.QueryRow(`SELECT state FROM keeper_runs WHERE id = ?`, id).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: id=%d", store.ErrKeeperRunNotFound, id)
	}
	if err != nil {
		return fmt.Errorf("store: 回查 keeper 回合 id=%d 失败: %w", id, err)
	}
	return fmt.Errorf("%w: id=%d state=%s（queued 迁移仅对 running 行合法）", store.ErrKeeperRunTerminal, id, state)
}
