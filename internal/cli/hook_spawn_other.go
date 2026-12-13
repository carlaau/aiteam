//go:build !windows

// hook_spawn_other.go —— hook 观测层补挂 spawn 的非 Windows 兜底面（v0.5.2 T1
// P3-2 防御性修复的平台对偶，buildtag 拆分惯例对齐 proc_unix.go）：非 Windows
// 无 Job Object kill-on-close 连带终止面——hook 进程退出后子进程由 init 接管
// （reparent），兜底原样 exec.Start（P3-2 修复单口径：非 Windows 兜底原样）。
package cli

import (
	"os/exec"
)

// spawnDetached detached 后台起跑（spawnWatchDetached 的非 Windows 执行面）：
// 与修复前行为逐字节等价——无 SysProcAttr、参数数组直 exec（等价 shell:false，
// keeper 同款）、Start 后不 Wait（hook 进程即刻退出子进程交系统接管；进程组
// 归组与树杀管理面见 internal/keeper/proc.go，观测层零簿记不引入）。
func spawnDetached(bin string, args []string) error {
	cmd := exec.Command(bin, args...)
	return cmd.Start()
}
