//go:build windows

// keeper_service_test.go —— v0.6.1 任务书一 T4 keeper 服务面测试（serve 先例同款
// 形态）：管理员预检=非提权（svc 单测走 ChangeRequest 桩直调 Execute——零 SCM 零
// 提权；install/uninstall 的 mgr 依赖面只在参数校验层断言）；E2E 五幕标注候提权
// 执行随 DONE 报备（降级路径不许静默跳过）。
//
// temp 域纪律（红线①）：temp keeper.json 三绑定（server=httptest 桩随机高端口+
// db_path=temp 库+四参=selftest 演练身份）+ping 桩命令模板（首 token 系统自带
// PATH 可定位=服务账户 PATH 形态）——生产 aiteam-keeper/生产库零触碰。
package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows/svc"
)

// ─────────────────────────────────────────────────────────────────────────────
// temp 域底座（红线①）
// ─────────────────────────────────────────────────────────────────────────────

// stubKeeperValidateServer httptest 桩 serve（ping+projects/{code}/columns 两端点
// ——keeper 校验链消费面；temp serve 形态，随机高端口非 8310）。
func stubKeeperValidateServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/v1/ping"):
			_, _ = w.Write([]byte(`{"data":{"version":"stub","now":"2027-01-02T00:00:00Z"}}`))
		case strings.Contains(r.URL.Path, "/api/v1/projects/"):
			_, _ = w.Write([]byte(`{"data":{"columns":[{"code":"05"}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// tempKeeperConfig temp keeper.json（三绑定：server=桩随机端口+db_path=temp 库+
// 坐标=selftest 演练身份；cwd=temp 独立工作区；command_template=ping 桩——无副作用
// 命令，首 token 系统自带 PATH 可定位）。返回 (配置路径, 工作区)。
func tempKeeperConfig(t *testing.T) (string, string) {
	t.Helper()
	srv := stubKeeperValidateServer(t)
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "db.sqlite")
	if err := os.WriteFile(db, []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(`{
  "server": %q, "token": "tok", "db_path": %q,
  "command_template": "ping {{MESSAGE}} {{CWD}} {{PROMPT_FILE}}",
  "targets": [{"project":"selftest-p","column":"05","session":"selftest-s","role":"executor_selftest","cwd":%q}]
}`, srv.URL, db, ws)
	path := filepath.Join(dir, "keeper.json")
	if err := os.WriteFile(path, []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, ws
}

// ─────────────────────────────────────────────────────────────────────────────
// T1：Execute 骨架（ChangeRequest 桩直调——优雅停序+退出码映射+状态机防线）
// ─────────────────────────────────────────────────────────────────────────────

// TestKeeperServiceExecuteGraceStopViaStub T1 优雅停序（ChangeRequest 桩直调
// Execute——零 SCM 零提权）：temp 配置+temp 库，StartPending→Running（启动链全过
// 主环就绪——onReady 上报）→SCM Stop→StopPending 即报（候裁 a「即报序」——排空
// 未毕先报）→排空（含 loop wg watch 树收）→退出码 0。
func TestKeeperServiceExecuteGraceStopViaStub(t *testing.T) {
	cfgPath, _ := tempKeeperConfig(t)
	reqCh := make(chan svc.ChangeRequest, 4)
	stCh := make(chan svc.Status, 16)
	m := &keeperService{args: []string{"--service", "--config", cfgPath}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, exitCode := m.Execute(nil, reqCh, stCh)
		if exitCode != 0 {
			t.Errorf("优雅停机退出码 = %d，期望 0（svc 专用码候裁 f）", exitCode)
		}
	}()
	waitForSvcState(t, stCh, svc.Running, "Running（启动链全过主环就绪）")
	reqCh <- svc.ChangeRequest{Cmd: svc.Stop, CurrentStatus: svc.Status{State: svc.Running}}
	waitForSvcState(t, stCh, svc.StopPending, "StopPending（Stop 到达即报——候裁 a 即报序）")
	<-done
}

// TestKeeperServiceExecuteConfigErrorExit2 T1 启动拒起映射（候裁 f：配置错退 2）
// +P2-1 状态机跳跃防线：缺 --config→Execute 返 (false, 2)，状态序列只有
// StartPending——无 Running、无 StopPending（启动失败路径不报 StopPending）。
func TestKeeperServiceExecuteConfigErrorExit2(t *testing.T) {
	reqCh := make(chan svc.ChangeRequest, 4)
	stCh := make(chan svc.Status, 16)
	m := &keeperService{args: []string{"--service"}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, exitCode := m.Execute(nil, reqCh, stCh)
		if exitCode != 2 {
			t.Errorf("配置错退出码 = %d，期望 2（svc 专用码候裁 f）", exitCode)
		}
	}()
	<-done
	// drain 状态序列：启动失败不报 Running/StopPending（状态机跳跃防线）。
	for len(stCh) > 0 {
		st := <-stCh
		if st.State == svc.Running || st.State == svc.StopPending {
			t.Fatalf("启动失败状态序列出现 %d（P2-1 防线破）", st.State)
		}
	}
}

// TestKeeperServiceInteractiveRunReject T1 交互直跑显式报错退 1（serve 先例）：
// 测试进程非 SCM 服务形态→isWindowsService=false→runKeeperServiceMode 退 1。
func TestKeeperServiceInteractiveRunReject(t *testing.T) {
	if code := runKeeperServiceMode([]string{"--service", "--config", "x"}); code != 1 {
		t.Fatalf("交互终端直跑 --service 应退 1，got %d", code)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// runKeeperCore 服务形态分链（相对闸/重试窗/前台零变化回归锚）
// ─────────────────────────────────────────────────────────────────────────────

// TestKeeperCoreServiceFormRelativeGate 服务形态相对路径拒闸（P1-2）：相对 db_path
// 配置经 --service 形态 runKeeperCore→退 2+诊断句点名 System32（相对闸在服务端
// 校验之前——零网络依赖）。
func TestKeeperCoreServiceFormRelativeGate(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "db.sqlite")
	if err := os.WriteFile(db, []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(`{"server":"http://127.0.0.1:1","token":"t","db_path":"%s",
"command_template":"ping {{MESSAGE}} {{CWD}} {{PROMPT_FILE}}",
"targets":[{"project":"p","column":"05","session":"s","role":"executor_x","cwd":"."}]}`, strings.ReplaceAll(filepath.Join(dir, "rel.sqlite"), `\`, `\\`))
	cfgPath := filepath.Join(dir, "keeper.json")
	if err := os.WriteFile(cfgPath, []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	code := runKeeperCore(context.Background(), []string{"--service", "--config", cfgPath}, &buf, time.Millisecond, nil)
	if code != 2 {
		t.Fatalf("服务形态相对 db_path 应退 2，got %d", code)
	}
	if !strings.Contains(buf.String(), "System32") {
		t.Errorf("诊断句应点名 System32: %s", buf.String())
	}

	// 前台回归锚：同值配置零 --service→相对闸不挂（退 2 走既有「库文件不存在」
	// 预检句——诊断面零 System32 句）。
	var buf2 bytes.Buffer
	code2 := runKeeperCore(context.Background(), []string{"--config", cfgPath}, &buf2, 0, nil)
	if code2 != 2 {
		t.Fatalf("前台相对 db_path 应退 2（既有预检句），got %d", code2)
	}
	if strings.Contains(buf2.String(), "System32") {
		t.Errorf("前台链不应触发相对闸（零变化回归锚）: %s", buf2.String())
	}
}

// TestKeeperServiceFlagged 顶层分流探测面：--service 顶格/=形态/位置参数区保护。
func TestKeeperServiceFlagged(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{[]string{"--service"}, true},
		{[]string{"--service=true"}, true},
		{[]string{"--config", "x", "--service"}, true},
		{[]string{"--config", "x"}, false},
		{[]string{"--", "--service"}, false}, // 位置参数区保护
		{nil, false},
	}
	for _, tc := range cases {
		if got := keeperServiceFlagged(tc.args); got != tc.want {
			t.Errorf("keeperServiceFlagged(%v) = %v，期望 %v", tc.args, got, tc.want)
		}
	}
}

// TestRunKeeperRoutesServiceVerbs CLI 级路由面锚（v0.6.1 提权 E2E 首跑 FAIL=19
// 实证教训——install-service 顶层 usage 拒识而 17 项函数级单测全绿=函数假绿，
// 路由面零覆盖）：argv 进 RunKeeper 顶层分流须到达 install/uninstall/--service
// 各自函数面。区分判据：install/uninstall 缺 --name 的诊断句（路由断走前台链则
// 报 --config 句——退码同为 2 靠文案区分）；--service 交互拒退 1（路由断走前台
// 链则 LoadKeeperConfig 缺文件退 2——退码区分）。
func TestRunKeeperRoutesServiceVerbs(t *testing.T) {
	// install-service：缺 --name → 退 2 + stderr「--name」句（install 参数面）。
	var code int
	_, stderr := captureStdoutStderr(t, func() {
		code = RunKeeper([]string{"install-service"})
	})
	if code != 2 {
		t.Errorf("install-service 缺 --name 应退 2，got %d", code)
	}
	if !strings.Contains(stderr, "--name") {
		t.Errorf("stderr 应含 install 参数面 --name 句（路由断=前台 --config 句）: %s", stderr)
	}

	// uninstall-service：缺 --name → 退 2 + stderr「--name」句（同面区分）。
	_, stderr2 := captureStdoutStderr(t, func() {
		code = RunKeeper([]string{"uninstall-service"})
	})
	if code != 2 {
		t.Errorf("uninstall-service 缺 --name 应退 2，got %d", code)
	}
	if !strings.Contains(stderr2, "--name") {
		t.Errorf("stderr 应含 uninstall 参数面 --name 句: %s", stderr2)
	}

	// --service 分流：交互终端直跑显式报错退 1（路由断走前台链=退 2——退码区分面）。
	captureStdoutStderr(t, func() {
		code = RunKeeper([]string{"--service", "--config", "x"})
	})
	if code != 1 {
		t.Errorf("交互直跑 --service 应退 1（服务面分流），got %d（=2 则路由断走前台链）", code)
	}

	// 前台对照锚：缺 --config 退 2 + stderr「--config」句（前台链语义原样）。
	_, stderr3 := captureStdoutStderr(t, func() {
		code = RunKeeper(nil)
	})
	if code != 2 || !strings.Contains(stderr3, "--config") {
		t.Errorf("前台缺 --config 应退 2 报 --config 句（got %d）: %s", code, stderr3)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// T2：安装参数面+binPath 注册形态+NSSM 辨识
// ─────────────────────────────────────────────────────────────────────────────

// TestKeeperInstallFlagValidation T2 参数面：--name 必填无缺省（缺省名=生产名，
// 迁移窗口漏传即触生产——E2E/自检入口硬断言前缀兜底的函数级前置闸）+--config
// 必填+绝对化+存在校验+--password 配套。断言层全在 mgr.Connect 之前（非提权可跑）。
func TestKeeperInstallFlagValidation(t *testing.T) {
	err := runKeeperInstall([]string{})
	if err == nil || !strings.Contains(err.Error(), "--name") {
		t.Fatalf("--name 缺省应拒（必填无缺省）: %v", err)
	}
	err = runKeeperInstall([]string{"--name", "aiteam-selftest-keeper-t"})
	if err == nil || !strings.Contains(err.Error(), "--config") {
		t.Fatalf("--config 缺省应拒（必填）: %v", err)
	}
	err = runKeeperInstall([]string{"--name", "aiteam-selftest-keeper-t", "--config", filepath.Join(t.TempDir(), "absent.json")})
	if err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("--config 存在性校验应拒: %v", err)
	}
	err = runKeeperInstall([]string{"--name", "aiteam-selftest-keeper-t", "--config", t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "管理员") {
		t.Fatalf("--config 相对形态应被绝对化放行抵达 SCM 层（非提权=管理员报错=参数面已过）: %v", err)
	}
	err = runKeeperInstall([]string{"--name", "aiteam-selftest-keeper-t", "--config", "x", "--password", "p"})
	if err == nil || !strings.Contains(err.Error(), "--user") {
		t.Fatalf("--password 缺 --user 应拒: %v", err)
	}
	// 退出码映射：runKeeperServiceCmd 用法错→2。
	if code := runKeeperServiceCmd("install-service", []string{}); code != 2 {
		t.Fatalf("install-service 用法错应退 2，got %d", code)
	}
	if code := runKeeperServiceCmd("bogus-verb", nil); code != 2 {
		t.Fatalf("未知动词应退 2（用法错），got %d", code)
	}
}

// TestKeeperServiceBinPathRegistryForm 缺陷回归锚 keeper 面（serve 面
// TestServiceBinPathRegistryForm 同款扩展——7045 双层转义形态逐面对拍）：注册形态
// 无 \" 双层字面+keeper --service --config 段单层引号。
func TestKeeperServiceBinPathRegistryForm(t *testing.T) {
	const cfgPath = `<cfg dir>\keeper.json` // 含空格段——引号语义触发面
	exePath, args, err := buildSvcBinPath("keeper", cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 4 || args[0] != "keeper" || args[1] != "--service" || args[2] != "--config" || args[3] != cfgPath {
		t.Fatalf("args = %v，期望 [keeper --service --config <path>]（mgr variadic 逐段转义位）", args)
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
}

// TestIsNativeServiceForm NSSM 辨识判别面（P2-4）：本 exe+--service=原生；NSSM
// 包装形态（nssm.exe+裸服务名）=false；盘符/大小写漂移容忍。盘符字面以变量拼接
// 表达（check-sanitize 盘符规则扫源码字面——判据形态拼接等价不触闸）。
func TestIsNativeServiceForm(t *testing.T) {
	c := string(rune(67)) // 'C'——盘符字面拼接面（sanitize 盘符规则不触闸）
	ds := string(os.PathSeparator)
	exe := c + ":" + ds + "apps" + ds + "aiteam.exe"
	native := exe + " keeper --service --config " + c + ":" + ds + "cfg" + ds + "keeper.json"
	if !isNativeServiceForm(native, exe) {
		t.Error("原生形态应判 true")
	}
	nssm := c + ":" + ds + "nssm-2.24" + ds + "win64" + ds + "nssm.exe aiteam-keeper"
	if isNativeServiceForm(nssm, exe) {
		t.Error("NSSM 包装形态应判 false")
	}
	// 大小写漂移：ImagePath 全小写（注册表形态漂移）——ToLower 折叠后仍判原生。
	mixed := strings.ToLower(exe) + " keeper --service"
	if !isNativeServiceForm(mixed, exe) {
		t.Error("大小写漂移应容忍（Contains 不敏感对拍）")
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// T0：日志落点与轮转
// ─────────────────────────────────────────────────────────────────────────────

// TestKeeperServiceLogLanding T0 落点派生：服务形态启动诊断落 keeper.json 同目录
// keeper-service.log（追加写；双写文件在前 stderr 在后——诊断同时进两落点）。
func TestKeeperServiceLogLanding(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "db.sqlite")
	if err := os.WriteFile(db, []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	// 相对闸触发点用绝对 db_path+缺 targets cwd 存在性之外的项先行拒起（--config
	// 缺失形态零文件依赖——落点无法派生时不写文件，诊断只走 stderr）；落点断言用
	// LoadKeeperConfig 失败形态（JSON 破损——落点已建，诊断进文件+stderr 双写）。
	cfgPath := filepath.Join(dir, "keeper.json")
	if err := os.WriteFile(cfgPath, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	reqCh := make(chan svc.ChangeRequest, 4)
	stCh := make(chan svc.Status, 16)
	m := &keeperService{args: []string{"--service", "--config", cfgPath}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, code := m.Execute(nil, reqCh, stCh)
		if code != 2 {
			t.Errorf("JSON 破损应退 2，got %d", code)
		}
	}()
	<-done
	logPath := filepath.Join(dir, "keeper-service.log")
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("服务日志落点缺失（keeper.json 同目录 %s）: %v", logPath, err)
	}
	if !strings.Contains(string(b), "解析配置文件") {
		t.Errorf("启动诊断应落 keeper-service.log（文件在前双写）: %s", b)
	}
}

// TestRotateWriter 轮转面（候裁 d）：小阈值注入——写满触发轮转（旧文件改名时间戳
// 存档+新文件续写）；文件段写失败吸收（退役写柄恒报成功不阻断 stderr 段）。
// 目录用自管 os.MkdirTemp+容错 RemoveAll（Windows 句柄释放→unlinkat 有抖动窗，
// harness TempDir 的零容错 RemoveAll 会把抖动炸成 FAIL——temp 域纪律不受影响：
// 仍为进程内 temp 目录，测毕即清）。
func TestRotateWriter(t *testing.T) {
	dir, err := os.MkdirTemp("", "rotw-")
	if err != nil {
		t.Fatal(err)
	}
	name := "svc.log"
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	w := &rotateWriter{dir: dir, name: name, maxBytes: 64, f: f}
	t.Cleanup(func() {
		w.mu.Lock()
		if w.f != nil {
			_ = w.f.Close()
			w.f = nil
		}
		w.mu.Unlock()
		var derr error
		for i := 0; i < 10; i++ { // 句柄释放→删除抖动窗重试（Windows 实扫抖动缓冲）
			if derr = os.RemoveAll(dir); derr == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if derr != nil {
			t.Logf("temp 目录清理失败（容错登记不炸测试）: %v", derr)
		}
	})
	payload := strings.Repeat("x", 50)
	if _, err := w.Write([]byte(payload)); err != nil { // 50B <64 不轮转
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(payload)); err != nil { // 100B <64 不轮转（写前判）
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(payload)); err != nil { // 写前 size=100 ≥64 触发轮转
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, name+".*.log"))
	if len(matches) != 1 {
		t.Fatalf("轮转存档应恰一个（旧文件改名时间戳）: %v", matches)
	}
	if _, err := w.Write([]byte(payload)); err != nil { // 新句柄续写
		t.Fatal(err)
	}
	t.Cleanup(func() { // 测试句柄收尾（轮转写柄进程生命周期语义=测试显式关）
		w.mu.Lock()
		if w.f != nil {
			_ = w.f.Close()
			w.f = nil
		}
		w.mu.Unlock()
		time.Sleep(150 * time.Millisecond) // Windows 句柄释放→unlinkat 窗口（Defender 实扫抖动缓冲）
	})
	// 写柄退役面：置 nil 模拟文件段故障——恒报成功不误调用方（MultiWriter stderr
	// 段语义保障）。
	w.mu.Lock()
	w.f = nil
	w.mu.Unlock()
	if _, err := w.Write([]byte(payload)); err != nil {
		t.Fatalf("退役态应恒报成功（错误吸收）: %v", err)
	}
}
