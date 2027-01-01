//go:build windows

package cli

// serve_service_test.go —— v0.6-M64 W-B 测试（T1 svc.Handler 单测+T2 安装参数面+
// T3 端口占用探测+T4 阈值守卫）：管理员预检=非提权（ledger 留痕）——svc 单测走
// ChangeRequest 桩直调 Execute（零 SCM）；install/优雅 stop/强杀自愈 E2E 三幕
// 标注「候用户提权执行」随 DONE 报备（任务书 W-B T6 降级路径写死，不静默跳过）。

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"aiteam/internal/config"
	"golang.org/x/sys/windows/svc"
)

// TestPortHeldHintParsing T3 探测解析面（netstat 输出桩注入——零真实命令依赖）：
// LISTENING 行取本地地址尾 :port 的 pid；非 LISTENING/他端口行不误计；解析失败
// 降级教学句不含 pid。
func TestPortHeldHintParsing(t *testing.T) {
	old := netstatProbeCmd
	t.Cleanup(func() { netstatProbeCmd = old })
	netstatProbeCmd = func(context.Context) (string, error) {
		return strings.Join([]string{
			"",
			"  Proto  Local Address          Foreign Address        State           PID",
			"  TCP    0.0.0.0:8310           0.0.0.0:0              LISTENING       4242",
			"  TCP    127.0.0.1:83100        127.0.0.1:1            TIME_WAIT       99",
			"  TCP    127.0.0.1:8310         127.0.0.1:2            ESTABLISHED     777",
		}, "\n"), nil
	}
	pid, ok := probePortPid(context.Background(), "8310")
	if !ok || pid != 4242 {
		t.Fatalf("probePortPid = (%d, %v)，期望 (4242, true)——LISTENING 行且本地地址尾 :8310", pid, ok)
	}
	hint := portHeldHint("0.0.0.0:8310")
	if !strings.Contains(hint, "pid=4242") || !strings.Contains(hint, "taskkill /PID 4242") {
		t.Errorf("portHeldHint 缺占用 pid 与 taskkill 直引句: %s", hint)
	}

	// 探测失败降级：教学句保留（netstat 定位句），不含 pid。
	netstatProbeCmd = func(context.Context) (string, error) { return "", context.DeadlineExceeded }
	if _, ok := probePortPid(context.Background(), "8310"); ok {
		t.Fatal("探测失败应 (0,false)")
	}
	hint2 := portHeldHint("0.0.0.0:8310")
	if !strings.Contains(hint2, "netstat -ano | findstr :8310") || strings.Contains(hint2, "pid=") {
		t.Errorf("降级教学句形态不符: %s", hint2)
	}
}

// TestServeUsageRejectsPositional 回归锚：位置参数拒绝面在 --service flag 增列后
// 保持（审查 Important 1 既有语义零回归）。
func TestServeUsageRejectsPositional(t *testing.T) {
	err := serve(context.Background(), []string{"myconfig.json"}, nil)
	if err == nil || !strings.Contains(err.Error(), "位置参数") {
		t.Fatalf("位置参数应报用法错，实际: %v", err)
	}
}

// TestValidateRejectsNegativeThresholds T4 阈值守卫：负值启动期拒绝（真裸奔面
// 收编）；显式 0 放行（运行期兜底语义——handler_sentinels ≤0 回退先例）；缺省
// 全正值照常绿。
func TestValidateRejectsNegativeThresholds(t *testing.T) {
	base := config.Default()
	if err := base.Validate(); err != nil {
		t.Fatalf("缺省配置应绿: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*config.ServerConfig)
		key    string
	}{
		{"heartbeat 负值", func(c *config.ServerConfig) { c.Session.HeartbeatTimeoutSec = -1 }, "session.heartbeat_timeout_sec"},
		{"poll_interval 负值", func(c *config.ServerConfig) { c.Watch.PollIntervalSec = -5 }, "watch.poll_interval_sec"},
		{"sentinel_timeout 负值", func(c *config.ServerConfig) { c.Watch.SentinelTimeoutSec = -15 }, "watch.sentinel_timeout_sec"},
		{"board_interval 负值", func(c *config.ServerConfig) { c.Board.PollIntervalSec = -3 }, "board.poll_interval_sec"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := config.Default()
			tc.mutate(c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.key) || !strings.Contains(err.Error(), "不能为负值") {
				t.Fatalf("负值应拒启并点名键 %s，实际: %v", tc.key, err)
			}
		})
	}
	// 显式 0 放行（运行期兜底语义）。
	zero := config.Default()
	zero.Session.HeartbeatTimeoutSec = 0
	zero.Watch.SentinelTimeoutSec = 0
	if err := zero.Validate(); err != nil {
		t.Fatalf("显式 0 应放行（运行期兜底），实际: %v", err)
	}
}

// TestServiceBinPath T2 binPath 固化面（temp 二进制+--service 子命令形态）。
func TestServiceBinPath(t *testing.T) {
	exePath, args, err := serviceBinPath("")
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	if exePath != exe {
		t.Errorf("exePath = %s，期望自身 exe 绝对路径 %s（mgr.CreateService exepath 形参=裸 exe）", exePath, exe)
	}
	if len(args) != 2 || args[0] != "serve" || args[1] != "--service" {
		t.Fatalf("args = %v，期望 [serve --service]（mgr variadic args=逐段转义参数位）", args)
	}

	exePath2, args2, err := serviceBinPath("<cfg-dir>\\aiteam-config.json")
	if err != nil {
		t.Fatal(err)
	}
	if exePath2 != exe {
		t.Errorf("config 侧 exePath = %s，期望不变", exePath2)
	}
	if len(args2) != 4 || args2[2] != "--config" || args2[3] != `<cfg-dir>\aiteam-config.json` {
		t.Fatalf("config args = %v，期望 [serve --service --config <path>]", args2)
	}
}

// TestServiceBinPathRegistryForm 缺陷回归锚（提权 E2E 首跑 7045 实证修复对拍）：
// mgr.CreateService（mgr.go:121-123）注册面=EscapeArg(exepath)+逐段 EscapeArg(args)。
// 旧实现把整条命令行（exe 引号+args+--config 引号）拼成单个 binaryPath 传入 exepath
// 形参→EscapeArg 对已含引号串再转义→注册出双层转义字面（事件 7045 服务文件名形态=
// 引号包整串且内部引号全反斜杠转义）→SCM 无法解析镜像→start exit 5。
// 修复后形态对拍：逐段转义结果**无 \" 双层字面**且与裸 sc create binPath= 同型。
func TestServiceBinPathRegistryForm(t *testing.T) {
	const cfgPath = `<cfg dir>\aiteam-config.json` // 含空格段——引号语义触发面
	exePath, args, err := serviceBinPath(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	// mgr.go:121-123 转义同型模拟（x/sys v0.30.0 对码）。
	registry := syscall.EscapeArg(exePath)
	for _, a := range args {
		registry += " " + syscall.EscapeArg(a)
	}
	if strings.Contains(registry, `\"`) {
		t.Fatalf("注册面含 \\\" 双层转义字面（7045 缺陷形态回归）: %s", registry)
	}
	if !strings.Contains(registry, `--config`) || !strings.Contains(registry, `"`) {
		t.Errorf("注册面缺 --config 段或单层引号形态: %s", registry)
	}
	// 含空格 config 段=单层引号包裹（EscapeArg 语义——与裸 sc create binPath= 同型）。
	if !strings.Contains(registry, syscall.EscapeArg(cfgPath)) {
		t.Errorf("注册面 config 段非单段转义形态: %s", registry)
	}
}

// TestInstallFlagValidation T2 参数面：--password 缺 --user 拒；缺省服务名=aiteam
// （temp 测试面=--name aiteam-selftest-* 显式覆盖，红线①）。
func TestInstallFlagValidation(t *testing.T) {
	err := runServeInstall([]string{"--password", "x"})
	if err == nil || !strings.Contains(err.Error(), "--user") {
		t.Fatalf("--password 缺 --user 应拒: %v", err)
	}
	var f serveInstallFlags
	if err := parseServeInstallFlags("install-service", []string{}, &f); err != nil {
		t.Fatal(err)
	}
	if f.name != defaultServiceName {
		t.Errorf("缺省服务名 = %q，期望 %q（运维一致性锚）", f.name, defaultServiceName)
	}
}

// TestServiceExecuteGraceStopViaStub W-B T1 svc.Handler 单测（ChangeRequest 桩直调
// Execute——零 SCM 零提权）：temp 配置+temp 库，SCM Stop 请求→cancel→serve 既有
// shutdown 语义收敛→Running 状态先报→StopPending 收尾→退出码 0（优雅停机=进程
// 真退+端口释放+锁释放的服务面镜像）。
func TestServiceExecuteGraceStopViaStub(t *testing.T) {
	// temp 配置文件（temp 库目录——红线① temp 域）。
	dir := t.TempDir()
	cfgPath := writeTempServeConfig(t, dir, pickFreePort(t))

	reqCh := make(chan svc.ChangeRequest, 4)
	stCh := make(chan svc.Status, 16)
	m := &serveService{args: []string{"--config", cfgPath}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, exitCode := m.Execute(nil, reqCh, stCh)
		if exitCode != 0 {
			t.Errorf("优雅停机退出码 = %d，期望 0", exitCode)
		}
	}()

	// 等 Running（Listen 就绪——ready 回调报 SCM）。
	waitForSvcState(t, stCh, svc.Running, "Running（Listen 就绪）")
	// SCM Stop 请求 → Execute 内 cancel → 既有 shutdown 语义。
	reqCh <- svc.ChangeRequest{Cmd: svc.Stop, CurrentStatus: svc.Status{State: svc.Running}}
	waitForSvcState(t, stCh, svc.StopPending, "StopPending（停机报告）")
	<-done
}

// writeTempServeConfig temp 配置文件（红线①：temp 库目录+temp 端口，绝不触碰
// 生产 8310 与生产库文件；db 绝对路径——serve 链相对路径按 exe 目录解析，测试
// 二进制在 go-build 临时目录会落错点）。
func writeTempServeConfig(t *testing.T, dir string, port int) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"listen": fmt.Sprintf("127.0.0.1:%d", port),
		"db":     map[string]any{"type": "sqlite", "path": filepath.Join(dir, "test.db")},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "aiteam-config.json")
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// pickFreePort 取临时空闲端口（temp serve 配置——红线①零触碰生产 8310）。
func pickFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// waitForSvcState 轮询 svc.Status chan 到目标态（SCM 报告序列断言面）。
func waitForSvcState(t *testing.T, ch <-chan svc.Status, want svc.State, what string) {
	t.Helper()
	deadline := time.After(15 * time.Second)
	for {
		select {
		case st := <-ch:
			if st.State == want {
				return
			}
		case <-deadline:
			t.Fatalf("等待 SCM 状态 %s 超时", what)
		}
	}
}
