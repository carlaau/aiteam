//go:build unix

// proc_unix.go —— 进程树归属 Unix 实现（b1-spec R5.3/R5.4①，M-44，T5）：setpgid
// 进程组归组（fork 后 exec 前落组——子进程零归组窗口，孙进程随组继承不逃逸，
// Job Object 挂起起跑→归组→恢复的同族语义）；树杀=负 pgid 组杀整组。keeper 死
// 时进程组不随灭——Unix 逃逸面由 R5.4① 启动清扫兜底（spec 原语：清扫主要服务
// Unix 进程组逃逸与 Job 外进程）。身份探测=/proc 命令行全文+starttime。
package keeper

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// procImpl 树实现（Unix）：Setpgid 使树根自为组长（其 pid=组 id）。
type procImpl struct {
	cmd *exec.Cmd
}

// startImpl 归组起跑：SysProcAttr.Setpgid 在子进程 fork 后、exec 前落组——
// exec 前不存在可派生孙进程的窗口（零归组窗口）。
func startImpl(argv []string, dir string, env []string, stdout, stderr io.Writer) (*procImpl, error) {
	if len(argv) == 0 {
		return nil, errors.New("spawn 参数为空")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return &procImpl{cmd: cmd}, cmd.Start()
}

func (i *procImpl) procPid() int { return i.cmd.Process.Pid }

// killTree 树杀（R5.3）：负 pgid 组杀（SIGKILL 整组含孙进程）；组已散（ESRCH）
// 回退补杀根 pid 兜底（防根非组长形态）。已死=幂等零动作。
func (i *procImpl) killTree() error {
	if err := syscall.Kill(-i.cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	if err := syscall.Kill(i.cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// wait 等根进程退出（exec.Cmd.Wait 收割+管道排空一体）：code=退出码；err 保留
// exec.ExitError 原文（「exit status N」——收割判定日志留痕面，loop.go
// classifyWatchExit 记 err 字段），系统面失败 code=-1。
func (i *procImpl) wait() (int, error) {
	err := i.cmd.Wait()
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), err
	}
	return -1, err
}

// release Unix 无归组句柄面——零动作。
func (i *procImpl) release() {}

// ─────────────────────────────────────────────────────────────────────────────
// 身份探测与遗留树清扫（R5.4① Unix 主战场面）
// ─────────────────────────────────────────────────────────────────────────────

// init 命令行通道可用性登记（R5.4① AND 双通道）：/proc/<pid>/cmdline 可读——
// 双通道核验开（cmdline 特征+启动时刻 AND，见 proc.go identityMatches）。
func init() { procSweepCmdlineChannel = true }

// queryProcInfo /proc 探测：cmdline 全文（NUL 转空格）+starttime（stat 字段 22
// jiffies，经 /proc/stat btime 换算 wall clock；USER_HZ=100 同 procfs 生态惯例）。
// 非 Linux unix 平台读面失败自然降级（cmdline/createdAt 缺席→身份核验保守 skip）。
func queryProcInfo(pid int) (procInfo, bool) {
	dir := "/proc/" + strconv.Itoa(pid)
	if _, err := os.Stat(dir); err != nil {
		return procInfo{}, false
	}
	var info procInfo
	if b, err := os.ReadFile(dir + "/cmdline"); err == nil {
		info.cmdline = strings.ReplaceAll(string(b), "\x00", " ")
	}
	if b, err := os.ReadFile(dir + "/stat"); err == nil {
		if ticks, ok := procStatStartTime(string(b)); ok {
			info.createdAt = time.Unix(btimeSeconds()+ticks/100, 0).UTC()
		}
	}
	return info, true
}

// procStatStartTime /proc/<pid>/stat 的 starttime（jiffies）：comm 字段可含空格
// 括号——取最后一个 ')' 之后，自字段 3（state）起算第 19 个=全表字段 22。
func procStatStartTime(s string) (int64, bool) {
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return 0, false
	}
	v, err := strconv.ParseInt(f[19], 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// btimeSeconds 系统启动时刻（/proc/stat btime，epoch 秒）。读失败=0（降级方向
// 保守：created 退化为早于 started_at → 身份不符 → skip 不杀，零误杀方向）。
func btimeSeconds() int64 {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "btime ") {
			if v, err := strconv.ParseInt(strings.TrimSpace(line[len("btime "):]), 10, 64); err == nil {
				return v
			}
		}
	}
	return 0
}

// killTreeByRootImpl 遗留树清扫杀树（R5.4① Unix 主战场）：根=组长（startImpl
// Setpgid 保证）——负 pgid 组杀整组；组面失败回退补杀根 pid（防根非组长形态）。
// ESRCH（组/pid 已死）=幂等零动作。
func killTreeByRootImpl(root int) error {
	if err := syscall.Kill(-root, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("组杀失败（pgid=-%d）: %w", root, err)
	}
	if err := syscall.Kill(root, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("补杀根失败（pid=%d）: %w", root, err)
	}
	return nil
}
