//go:build windows

// proccheck_windows.go —— W-A T2 查岗 helper Windows 实现（OpenProcess+GetExitCodeProcess
// 终判活+GetProcessTimes 创建时刻——keeper/proc_windows.go queryProcInfo 先例同型；
// x/sys/windows 在 go.mod 既有 module 内，依赖面零新增）。以 build-tag 与 unix 面
// 隔离（proc_windows/proc_unix 先例）；store 层零触碰。
package server

import (
	"time"

	"golang.org/x/sys/windows"
)

// procStillActive 进程对象「仍活」退出码（STATUS_PENDING 惯用值——与 keeper 侧
// queryProcInfo 同口径：GetExitCodeProcess 对已终止进程返回其实际退出码，可开句柄
// 的僵尸对象由此终判为死）。
const procStillActive = 0x00000103

// probeProcInfoImpl 查岗实现：OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION) 失败
// =死/不可达（alive=false）；GetExitCodeProcess≠STATUS_PENDING=已终止（死）；
// GetProcessTimes 失败=活但创建时刻不可读（零值——调用方降级 residual 核验异常）。
func probeProcInfoImpl(pid int) (time.Time, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return time.Time{}, false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return time.Time{}, false
	}
	if code != procStillActive {
		return time.Time{}, false
	}
	var createT, exitT, kerT, usrT windows.Filetime
	if err := windows.GetProcessTimes(h, &createT, &exitT, &kerT, &usrT); err != nil {
		return time.Time{}, true
	}
	return time.Unix(0, createT.Nanoseconds()).UTC(), true
}
