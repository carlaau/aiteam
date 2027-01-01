//go:build !windows

// serve_service_other.go —— v0.6-M64 W-B T1/T2 非 Windows stub（任务书 W-B T1
// stub 行为定义：GOOS=linux 下 `--service`/`install-service` 显式报「Windows-only
// 功能」非静默忽略——GOOS=linux 交叉编译红线的服务化隔离面）。
package cli

import (
	"context"
	"errors"
	"fmt"
)

// errWindowsOnly Windows-only 功能显式报错（stub 面——服务化部署域为 Windows-only）。
var errWindowsOnly = errors.New("Windows-only 功能")

// runServiceMode 非 Windows stub：--service 显式报错。
func runServiceMode(_ context.Context, _ []string, _ string) error {
	return fmt.Errorf("%w: aiteam serve --service（Windows SCM 服务形态；unix 部署面用进程管理器直跑前台形态）", errWindowsOnly)
}

// runServeServiceCmd 非 Windows stub：install/uninstall-service 显式报错。
func runServeServiceCmd(verb string, _ []string) error {
	return fmt.Errorf("%w: aiteam serve %s（Windows SCM 服务安装面）", errWindowsOnly, verb)
}
