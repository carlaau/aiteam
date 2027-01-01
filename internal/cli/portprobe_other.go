//go:build !windows

// portprobe_other.go —— W-B T3 非 Windows 面（GOOS=linux 交叉编译过；unix 侧教学
// 句用 ss/lsof 惯例文案，不做程序化探测——服务化部署面为 Windows-only）。
package cli

import (
	"context"
	"fmt"
	"net"
)

// portHeldHint bind 失败附加教学句（非 Windows 形态——定位句按 unix 惯例）。
func portHeldHint(cfgListen string) string {
	port := ""
	if _, p, err := net.SplitHostPort(cfgListen); err == nil && p != "0" {
		port = p
	}
	if port == "" {
		return ""
	}
	return fmt.Sprintf("——端口可能被占用（定位占用进程：ss -ltnp 'sport = :%s'；若为孤儿残留：kill <pid> 后重启服务）", port)
}

// probePortPid 非 Windows 恒 (0, false)（程序化探测不入本面——签名对齐测试面）。
func probePortPid(_ context.Context, _ string) (int, bool) { return 0, false }
