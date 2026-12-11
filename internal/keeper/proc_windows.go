//go:build windows

// proc_windows.go —— 进程树归属 Windows 实现（b1-spec R5.3/R5.4①，M-44，T5）：
// 每树一 Job Object（JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE 兜底——keeper 死=句柄闭
// =整树灭，不孤儿）；归组时序=CREATE_SUSPENDED 起跑→AssignProcessToJobObject→
// ResumeThread——归组确认后才放行，防归组窗口期派生孙进程逃逸出 Job（零新增
// 依赖：go.mod 既有 golang.org/x/sys 承载）。树杀=TerminateJobObject（Job 全员
// 含孙进程；嵌套 job 形态孙进程随 Job 继承一并灭）。遗留树清扫（Job 外兜底面）=
// 工具链快照建父子表遍历后代逐个 TerminateProcess；身份探测=GetProcessTimes
// 创建时刻（他进程完整命令行读取需 PEB 内存面，x/sys 零依赖红线外不做——身份
// 核验设计=命令行+创建时刻 AND 双通道，Windows 命令行通道不可得=pid 仍活一律
// skipped 不杀〔P1-5：自家遗留树已被 Job 整树灭——重启时 pid 活必非自家树，
// 单通道判只会假阳；见 proc.go identityMatches 头注〕）。
package keeper

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// procStillActive 进程对象「仍活」退出码（STATUS_PENDING 惯用值——GetExitCodeProcess
// 对已终止进程返回其实际退出码，可开句柄的僵尸对象由此终判为死）。
const procStillActive = 0x00000103

// procImpl 树实现（Windows）：job=该树专属 Job Object 句柄；hProc=树根进程句柄
// （Wait/回退杀根用）；管道四件=树根 stdio（父侧写端 Wait 收尾关闭→拷贝
// goroutine EOF 排空——exec.Cmd 同款生命周期契约）。
type procImpl struct {
	job     windows.Handle
	hProc   windows.Handle
	pid     int
	stdoutR *os.File
	stderrR *os.File
	stdoutW *os.File
	stderrW *os.File
	copyWG  sync.WaitGroup
	once    sync.Once
}

// startCriticalMu spawn 临界区互斥（P1-3）：CreateProcess 的 bInheritHandles=true
// 继承「当下全部可继承句柄」——「置继承标志→CreateProcess→清继承标志」区间若无
// 互斥，并发 spawn 的另一 CreateProcess 会落在窗口内复制本树的管道写端副本，先
// 起跑树的 wait() 要等后起树全部退出才 EOF（回合被后起回合拖住误记超时/回合被
// 常驻 watch 拖住——aba6d30 同机制在 CreateProcess 之前的窗口残留）。包级 Mutex
// 串行化进程创建（毫秒级代价可接受）；STARTUPINFOEX+PROC_THREAD_ATTRIBUTE_HANDLE_LIST
// 白名单精确继承=登记不本批。
var startCriticalMu sync.Mutex

// startImpl 挂起起跑→归组→恢复（R5.3 归组时序）。成功返回后子进程已在树内运行。
func startImpl(argv []string, dir string, env []string, stdout, stderr io.Writer) (*procImpl, error) {
	if len(argv) == 0 {
		return nil, errors.New("spawn 参数为空")
	}
	exe, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, fmt.Errorf("可执行文件解析失败: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, err
	}
	p := &procImpl{stdoutR: stdoutR, stderrR: stderrR, stdoutW: stdoutW, stderrW: stderrW}
	fail := func(e error) (*procImpl, error) {
		p.closeFiles()
		return nil, e
	}

	// std 句柄可继承（syscall.StartProcess 同款——子进程继承写端；stdin=NUL
	// 空设备，读 stdin 即空，行为对齐 os/exec 缺省 Stdin 形态）。
	nul, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return fail(err)
	}
	defer nul.Close()
	// ── spawn 临界区起（startCriticalMu；清继承标志完成即窗口闭合——创建期间的
	// 全部早退路径经 defer Unlock 释放）。
	startCriticalMu.Lock()
	defer startCriticalMu.Unlock()
	for _, f := range []*os.File{nul, stdoutW, stderrW} {
		if err := windows.SetHandleInformation(windows.Handle(f.Fd()), windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return fail(err)
		}
	}

	// 树专属 Job Object（KILL_ON_JOB_CLOSE：keeper 死=句柄闭=整树灭，R5.3）。
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fail(err)
	}
	p.job = job
	limit := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limit)), uint32(unsafe.Sizeof(limit))); err != nil {
		return fail(err)
	}

	// 命令行（exec.Cmd 同形态：解析后全路径落首 token=子进程 argv[0]）与环境块。
	cl := windows.EscapeArg(exe)
	for _, a := range argv[1:] {
		cl += " " + windows.EscapeArg(a)
	}
	clp, err := windows.UTF16PtrFromString(cl)
	if err != nil {
		return fail(err)
	}
	exep, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return fail(err)
	}
	var dirp *uint16
	if dir != "" {
		if dirp, err = windows.UTF16PtrFromString(dir); err != nil {
			return fail(err)
		}
	}
	var envp *uint16
	if env != nil {
		blk := buildEnvBlock(env)
		envp = &blk[0]
	}

	si := &windows.StartupInfo{
		Flags:     windows.STARTF_USESTDHANDLES,
		StdInput:  windows.Handle(nul.Fd()),
		StdOutput: windows.Handle(stdoutW.Fd()),
		StdErr:    windows.Handle(stderrW.Fd()),
	}
	var pi windows.ProcessInformation
	// CREATE_SUSPENDED：主线程挂起起跑——归组确认前子进程零执行零派生。
	// 显式 env 时环境块为 UTF-16（buildEnvBlock），必须带 CREATE_UNICODE_ENVIRONMENT
	// 旗标——缺旗标被按 ANSI 解读（实测 ERROR_INVALID_PARAMETER）。
	creationFlags := uint32(windows.CREATE_SUSPENDED)
	if env != nil {
		creationFlags |= windows.CREATE_UNICODE_ENVIRONMENT
	}
	if err := windows.CreateProcess(exep, clp, nil, nil, true, creationFlags, envp, dirp, si, &pi); err != nil {
		return fail(fmt.Errorf("CreateProcess: %w", err))
	}
	p.pid, p.hProc = int(pi.ProcessId), pi.Process

	// 归组（挂起态确认成功）→恢复（放行执行）。
	if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Thread)
		_ = windows.CloseHandle(pi.Process) // 根进程句柄一并关（P3-6：防句柄泄漏）
		return fail(fmt.Errorf("AssignProcessToJobObject: %w", err))
	}
	_, _ = windows.ResumeThread(pi.Thread)
	_ = windows.CloseHandle(pi.Thread)

	// 起跑后清除父侧写端副本的继承标志（b1-T7 E2E 实测缺陷回归修复）：句柄继承
	// 只发生在 CreateProcess 起跑瞬间——前置标志是把写端交给本子进程的必要态；
	// 但父侧副本此后仍带 HANDLE_FLAG_INHERIT，keeper 后续任何 spawn（watch 子
	// 哨兵 tick 级探测/驻留代挂）都会经 bInheritHandles=true 继承链复制持有本树
	// 的管道写端。树根退出后 wait() 关闭父侧写端时仍有活副本在外，io.Copy 永不
	// EOF→copyWG.Wait() 挂死→executeRun 卡死、登记行永停 running、run 时限杀树
	// 分支（位于 waitCh 之后）永不执行。清标志后继承链对本树的写端闭合，EOF 语义
	// 恢复「父侧写端关闭+子进程退出」双条件（exec.Cmd 同款契约）。
	for _, f := range []*os.File{p.stdoutW, p.stderrW} {
		if err := windows.SetHandleInformation(windows.Handle(f.Fd()), windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			// 清除失败=泄漏形态回潮（后续 spawn 会复制写端持有一份）——保守起见
			// 按起跑失败处置：灭树收尾，不留一个 EOF 语义已破的树。
			p.closeTreeAfterStartFailure(pi.Process)
			return fail(fmt.Errorf("清除父侧写端继承标志失败: %w", err))
		}
	}

	// 输出拷贝（读端→调用方 writer）：EOF 依赖 Wait 收尾关父侧写端+子进程退出
	// 关继承写端——exec.Cmd 同款契约（Wait 前 goroutine 阻塞属正常生命周期）。
	p.copyWG.Add(2)
	go func() { defer p.copyWG.Done(); _, _ = io.Copy(stdout, stdoutR) }()
	go func() { defer p.copyWG.Done(); _, _ = io.Copy(stderr, stderrR) }()
	return p, nil
}

// buildEnvBlock 环境块 UTF-16（每条 key=value \0 结尾、块尾双 \0；`=` 开头的
// 系统隐藏变量剔除——CreateProcess 语境非法形态）。
func buildEnvBlock(env []string) []uint16 {
	var blk []uint16
	for _, kv := range env {
		if strings.HasPrefix(kv, "=") {
			continue
		}
		blk = append(blk, utf16.Encode([]rune(kv))...)
		blk = append(blk, 0)
	}
	return append(blk, 0)
}

func (i *procImpl) procPid() int { return i.pid }

// killTree 树杀（R5.3）：TerminateJobObject 一击灭 Job 全员（含孙进程）；Job 面
// 失败回退杀根（孙进程由 KILL_ON_JOB_CLOSE/启动清扫兜底）。闸=Job 句柄未释放
// （i.job!=0）：树已收尾（release/closeFiles 后句柄已闭）=幂等零动作；根进程死
// 活不短路（P1-2）——根已退但后代仍持继承 stdio 写端时必须灭 Job（后代灭→写端
// 闭→wait 的 EOF 收敛；TerminateJobObject 对空 Job 调用无害，原「防 Wait 收尾
// release 后对闭句柄 Terminate」的意图由本闸承担）。
func (i *procImpl) killTree() error {
	if i.job == 0 {
		return nil // Job 句柄已释放（树已收尾）——幂等零动作
	}
	if err := windows.TerminateJobObject(i.job, 1); err != nil {
		return windows.TerminateProcess(i.hProc, 1)
	}
	return nil
}

// waitIOGrace wait 的 I/O 收尾宽限（P1-2）：管道 EOF 需「父侧写端关闭+全部继承
// 写端副本关闭」双条件——极端形态（杀树到点前后代尚持写端的竞态窗/后代经继承链
// 复制持写端而树未灭）下根已退而 EOF 不至，copyWG.Wait 无界挂死→executeRun 卡
// 死、登记行永停 running。参考 exec.Cmd WaitDelay 形态：宽限到点强关双侧读端令
// io.Copy 立即返回（挂起的 Read 随读端闭合收敛），拷贝 goroutine 必然退出。正常
// 路径 EOF 毫秒级收敛宽限不触发；2s=收敛绰余与停机/时限路径拖累的折中裁量。
const waitIOGrace = 2 * time.Second

// wait 等根进程退出（句柄级等待）+排空输出管道（关父侧写端→拷贝 goroutine EOF
// 收敛，宽限 waitIOGrace 兜底）：code=退出码；非零退出 err=「exit status N」
// （exec.ExitError 同文形态——收割判定日志留痕面，loop.go classifyWatchExit 记
// err 字段）；系统面失败 code=-1。
func (i *procImpl) wait() (int, error) {
	if _, err := windows.WaitForSingleObject(i.hProc, windows.INFINITE); err != nil {
		return -1, err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(i.hProc, &code); err != nil {
		return -1, err
	}
	_ = i.stdoutW.Close()
	_ = i.stderrW.Close()
	// I/O 收尾宽限（见 waitIOGrace）：正常=拷贝 goroutine EOF 收敛即返；宽限到
	// 点=强关双侧读端再等 goroutine 退出——copyWG.Wait 不再无界挂死。
	copied := make(chan struct{})
	go func() { i.copyWG.Wait(); close(copied) }()
	timer := time.NewTimer(waitIOGrace)
	defer timer.Stop()
	select {
	case <-copied:
	case <-timer.C:
		_ = i.stdoutR.Close() // 读端闭→挂着的 Read 返回→io.Copy 收敛
		_ = i.stderrR.Close()
		<-copied
	}
	_ = i.stdoutR.Close()
	_ = i.stderrR.Close()
	if code == 0 {
		return 0, nil
	}
	return int(int32(code)), fmt.Errorf("exit status %d", int(int32(code)))
}

// release 句柄释放（幂等）：Job 句柄关闭触发 KILL_ON_JOB_CLOSE 兜底灭残留
// （树已自然终了的正常路径为无进程零动作）。
func (i *procImpl) release() {
	i.once.Do(func() {
		if i.hProc != 0 {
			_ = windows.CloseHandle(i.hProc)
			i.hProc = 0
		}
		if i.job != 0 {
			_ = windows.CloseHandle(i.job)
			i.job = 0
		}
	})
}

func (i *procImpl) closeFiles() {
	for _, f := range []*os.File{i.stdoutR, i.stderrR, i.stdoutW, i.stderrW} {
		if f != nil {
			_ = f.Close()
		}
	}
	if i.job != 0 {
		_ = windows.CloseHandle(i.job)
		i.job = 0
	}
}

// closeTreeAfterStartFailure 起跑后段失败收尾（句柄继承标志清除失败路径专用）：
// 终止刚起跑的进程树（TerminateJobObject——归组已完成）+关根句柄与线程面残留+
// 关全部管道文件。与 Assign 失败路径同形态，供 startImpl fail 闭包外的后段复用。
func (i *procImpl) closeTreeAfterStartFailure(hProc windows.Handle) {
	_ = windows.TerminateJobObject(i.job, 1)
	_ = windows.CloseHandle(hProc)
	i.closeFiles()
	i.job = 0
}

// ─────────────────────────────────────────────────────────────────────────────
// 身份探测与遗留树清扫（R5.4① 兜底面）
// ─────────────────────────────────────────────────────────────────────────────

// init 命令行通道可用性登记（R5.4① AND 双通道）：Windows 无命令行探测面
// （PEB 内存面超 x/sys 零依赖红线）——仅启动时刻单通道单判（已知限制照实登记，
// 见 proc.go identityMatches 头注）。
func init() { procSweepCmdlineChannel = false }

// queryProcInfo 进程身份探测：OpenProcess+GetExitCodeProcess（终判活——可开句柄
// 的已终止僵尸对象判死）+GetProcessTimes（创建时刻）。cmdline 恒空（读取面不落
// x/sys 零依赖红线——见文件头注）。
func queryProcInfo(pid int) (procInfo, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return procInfo{}, false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return procInfo{}, false
	}
	if code != procStillActive {
		return procInfo{}, false // 已终止（含句柄未净的可开僵尸对象）
	}
	var createT, exitT, kerT, usrT windows.Filetime
	if err := windows.GetProcessTimes(h, &createT, &exitT, &kerT, &usrT); err != nil {
		return procInfo{}, true // 活但时刻不可读——身份双通道均不可用，调用方保守 skip
	}
	return procInfo{createdAt: time.Unix(0, createT.Nanoseconds()).UTC()}, true
}

// killTreeByRootImpl 遗留树清扫杀树（Job 外兜底面——keeper 死后 Job 已闭，幸存
// 树为逃逸形态）：工具链快照建父子表，BFS 收集根的后代；根先杀（防继续派生）
// 后代逐个终止。OpenProcess 失败（已死/不可达）=零动作——清扫竞态 benign。
func killTreeByRootImpl(root int) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return fmt.Errorf("进程快照失败: %w", err)
	}
	defer windows.CloseHandle(snap)
	children := map[uint32][]uint32{}
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for e := windows.Process32First(snap, &entry); e == nil; e = windows.Process32Next(snap, &entry) {
		children[entry.ParentProcessID] = append(children[entry.ParentProcessID], entry.ProcessID)
	}

	stack := []uint32{uint32(root)}
	seen := map[uint32]struct{}{uint32(root): {}}
	var descendants []uint32
	for len(stack) > 0 {
		pid := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range children[pid] {
			if _, dup := seen[c]; dup {
				continue
			}
			seen[c] = struct{}{}
			descendants = append(descendants, c)
			stack = append(stack, c)
		}
	}

	var firstErr error
	terminate := func(pid uint32) {
		h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
		if err != nil {
			return // 已死/不可达：零动作
		}
		if err := windows.TerminateProcess(h, 1); err != nil && firstErr == nil {
			firstErr = err
		}
		_ = windows.CloseHandle(h)
	}
	terminate(uint32(root))
	for _, d := range descendants {
		terminate(d)
	}
	return firstErr
}
