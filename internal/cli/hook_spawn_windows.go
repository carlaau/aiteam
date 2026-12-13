//go:build windows

// hook_spawn_windows.go —— hook 观测层补挂 spawn 的 Windows 分离面（v0.5.2 T1
// P3-2 防御性修复，与 internal/keeper/proc_windows.go 同款惯例对齐的 buildtag
// 拆分）：宿主 zcode 若以 kill-on-close Job Object 跑 hook 进程（Job 句柄闭=
// 整树灭——keeper proc_windows.go 头注实证的本仓已知机制），不带 breakaway 的
// spawn 会把补挂 watch 归入宿主 Job，hook 进程一退 watch 被连带终止=自愈生产
// 静默失效。本面起跑恒带 CREATE_BREAKAWAY_FROM_JOB|DETACHED_PROCESS——宿主 Job
// 开放 BREAKAWAY_OK 时子进程脱离宿主 Job，宿主杀树不再波及补挂哨兵。
//
// 失败口径（照 keeper 实况勿自创）：宿主 Job 未开 BREAKAWAY_OK 时带旗标
// CreateProcess 直接失败（ERROR_ACCESS_DENIED 级）——回退仅 DETACHED_PROCESS 的
// 普通起跑（=修复前现状行为，降级不更糟：至少挂上，连带风险回潮如实接受）；
// 回退仍失败才错误上抛，由 hookEnsureSentinel 走既有「stderr 一行诊断+跳过」
// 降级链（keeper spawn 失败口径=错误上抛+调用方诊断，spawn.go/loop.go 同源）。
package cli

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// spawnDetached detached 后台起跑（spawnWatchDetached 的 Windows 执行面）：
// 首选 BREAKAWAY+DETACHED 双旗标（脱离宿主 Job+脱离控制台），被宿主 Job 拒绝时
// 回退仅 DETACHED（降级路径，见文件头注）。
func spawnDetached(bin string, args []string) error {
	cmd := exec.Command(bin, args...) // 参数数组直 exec 等价 shell:false（keeper 同款）
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: uint32(windows.CREATE_BREAKAWAY_FROM_JOB) | uint32(windows.DETACHED_PROCESS),
	}
	if err := cmd.Start(); err == nil {
		return nil
	}
	// breakaway 被宿主 Job 拒绝——回退普通 detached 起跑（不带 BREAKAWAY）。
	retry := exec.Command(bin, args...)
	retry.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: uint32(windows.DETACHED_PROCESS),
	}
	return retry.Start()
}
