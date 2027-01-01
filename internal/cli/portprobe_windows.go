//go:build windows

// portprobe_windows.go —— v0.6-M64 W-B T3 端口占用 pid 探测（Windows 实现，候裁 c
// =命令行探测：netstat -ano 先例 serve.go serveLockHeldMessage 同型零依赖——Windows
// API GetExtendedTcpTable 超 x/sys 零依赖红线面不用）。探测失败（命令缺席/解析不
// 出）降级：调用方文案不含 pid 只留教学句。
package cli

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// portProbeTimeout netstat 探测上限（bind 失败路径附加探测——快速失败不拖垮报错路径）。
const portProbeTimeout = 5 * time.Second

// probePortPid 命令行探测端口占用 pid：netstat -ano 输出解析 LISTENING 行取本地
// 地址尾 :port 的行 pid。返回 (pid, ok)；零依赖（stdlib os/exec）。
// netstatProbeCmd 测试注入位（默认 netstat -ano；测试注入桩输出防真实命令依赖）。
var netstatProbeCmd = defaultNetstatProbe

func defaultNetstatProbe(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, portProbeTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "netstat", "-ano").Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// probePortPid 解析面纯函数（测试对拍锚）：LISTENING 且本地地址尾 :port → pid。
func probePortPid(ctx context.Context, port string) (int, bool) {
	out, err := netstatProbeCmd(ctx)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		// 形态：TCP  0.0.0.0:8310  0.0.0.0:0  LISTENING  1234
		if len(fields) < 5 || !strings.EqualFold(fields[3], "LISTENING") {
			continue
		}
		local := fields[1]
		if i := strings.LastIndexByte(local, ':'); i >= 0 && local[i+1:] == port {
			if pid, perr := strconv.Atoi(fields[len(fields)-1]); perr == nil && pid > 0 {
				return pid, true
			}
		}
	}
	return 0, false
}

// portHeldHint bind 失败附加教学句（T3 锚「脱管不可能再静默」）：探测出占用 pid
// 时给 taskkill 直引句；探测失败降级 netstat 定位句（不含 pid）。
func portHeldHint(cfgListen string) string {
	port := ""
	if _, p, err := net.SplitHostPort(cfgListen); err == nil && p != "0" {
		port = p
	}
	if port == "" {
		return ""
	}
	if pid, ok := probePortPid(context.Background(), port); ok {
		return fmt.Sprintf("——端口可能被占用（占用进程 pid=%d；若为孤儿残留：taskkill /PID %d 后重启服务）",
			pid, pid)
	}
	return fmt.Sprintf("——端口可能被占用（定位占用进程：netstat -ano | findstr :%s；若为孤儿残留：taskkill /PID <pid> 后重启服务）", port)
}
