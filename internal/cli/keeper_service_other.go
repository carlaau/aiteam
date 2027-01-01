//go:build !windows

// keeper_service_other.go —— v0.6.1 任务书一 keeper 服务化非 Windows stub
// （serve_service_other.go 同款隔离面——GOOS=linux 交叉编译红线的服务化面）：
// `--service`/`install-service`/`uninstall-service` 显式报「Windows-only 功能」
// 非静默忽略——unix 部署面服务化用进程管理器直跑前台形态。
package cli

import (
	"fmt"
	"os"
)

// runKeeperServiceMode 非 Windows stub：--service 显式报错（退出码 1——交互误用
// 面，非用法错；serve 先例 runServiceMode 同款退出码口径）。
func runKeeperServiceMode(_ []string) int {
	fmt.Fprintf(os.Stderr, "ERROR: aiteam keeper --service（Windows SCM 服务形态；unix 部署面用进程管理器直跑前台形态）\n")
	return 1
}

// runKeeperServiceCmd 非 Windows stub：install/uninstall-service 显式报错
// （退出码 1——服务安装面 Windows-only）。
func runKeeperServiceCmd(verb string, _ []string) int {
	fmt.Fprintf(os.Stderr, "ERROR: aiteam keeper %s（Windows SCM 服务安装面）\n", verb)
	return 1
}
