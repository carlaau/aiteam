package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aiteam/internal/client"
)

// internal/mcp 资源面测试（v0.5.2 Phase 3 T2，TDD 先红后绿）：resources/list/
// read/subscribe/unsubscribe 四方法协议面 + 订阅推送轮询（serve 摘要 diff 与
// events 文件 mtime/size diff 两源）+ 有状态化五点各一条（退订停轮询/stdout 写
// 互斥/goroutine 生命周期四口/serve 不可达退避与 stderr 噪音控制/板上态工具拒
// 身份覆盖——最后一条在 paneltools_test.go）。
//
// 驱动形态：常驻 stdio 会话（io.Pipe 注入 Serve——与 cli/integration_mcp_test.go
// 直调全链同构，进程边界换 goroutine）；轮询源全部注入式（ServeDigest 函数/
// EventsPath 函数），间隔毫秒级，窗口断言留足裕量防 CI 抖动。

// testPollInterval 轮询测试基础间隔（生产装配为 spec 建议 5s——测试用毫秒级）。
const testPollInterval = 10 * time.Millisecond

// ─────────────────────────────────────────────────────────────────────────────
// 常驻 stdio 会话夹具
// ─────────────────────────────────────────────────────────────────────────────

// lockedBuffer 并发安全 diag 缓冲（轮询 goroutine 与主循环并发写 stderr）。
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// stdioSession 常驻 stdio 服务端会话：管道注入 Serve（进程边界换 goroutine），
// 常驻读协程把响应/通知行泵进带缓冲 channel（超时读不孤儿化——超时后行留在
// channel 供后续读，不会丢行），diag 并发安全。
type stdioSession struct {
	srv    *Server
	inW    *io.PipeWriter
	lines  chan string
	code   chan int
	diag   *lockedBuffer
	cancel context.CancelFunc
}

// startStdioSession 起 server 常驻主环（ctx 可 cancel 模拟宿主取消口）。
func startStdioSession(t *testing.T, s *Server) *stdioSession {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	diag := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	ss := &stdioSession{
		srv: s, inW: inW,
		lines: make(chan string, 512),
		code:  make(chan int, 1), diag: diag, cancel: cancel,
	}
	go func() { ss.code <- s.Serve(ctx, inR, outW, diag) }()
	go func() {
		br := bufio.NewReader(outR)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				close(ss.lines) // 写端关闭/出错=读面终局
				return
			}
			ss.lines <- line
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = inW.Close()  // 解阻塞 ReadString
		_ = outW.Close() // 解阻塞 writeMessage（写端关=写即返错）
	})
	return ss
}

// send 写一行请求/通知（\n 结尾）。
func (ss *stdioSession) send(t *testing.T, line string) {
	t.Helper()
	if _, err := ss.inW.Write([]byte(line + "\n")); err != nil {
		t.Fatalf("写 stdin 失败: %v", err)
	}
}

// readLine 带超时读一行；ok=false=超时未得行（行不丢——仍在 channel 待取）。
func (ss *stdioSession) readLine(stage string, timeout time.Duration) (string, bool) {
	if timeout <= 0 {
		timeout = 0
	}
	select {
	case line, ok := <-ss.lines:
		if !ok || line == "" {
			return "", false
		}
		return line, true
	case <-time.After(timeout):
		return "", false
	}
}

// rpc 发带 id 请求并收匹配响应（途中夹带的通知行原样返回——轮询会话里通知与
// 响应交织是常态，顺序面断言只对「响应 id 恰等」负责）。返回 (响应, 途收通知)。
func (ss *stdioSession) rpc(t *testing.T, stage string, id int64, method, params string) (map[string]any, []map[string]any) {
	t.Helper()
	ss.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, id, method, params))
	var notes []map[string]any
	deadline := time.Now().Add(5 * time.Second)
	for {
		line, ok := ss.readLine(stage, time.Until(deadline))
		if !ok {
			t.Fatalf("%s 读响应超时（diag: %q）", stage, ss.diag.String())
		}
		m := decodeLine(t, strings.TrimRight(line, "\n"))
		if _, isNote := m["method"]; isNote {
			notes = append(notes, m)
			continue
		}
		if got := m["id"]; got != float64(id) {
			t.Fatalf("%s 响应 id = %v, want %v", stage, got, id)
		}
		return m, notes
	}
}

// wantNotification 断言一行为 resources/updated 通知且 params.uri 恰等。
func wantNotification(t *testing.T, stage string, m map[string]any) {
	t.Helper()
	method, _ := m["method"].(string)
	if method != "notifications/resources/updated" {
		t.Fatalf("%s 行 method = %v, want notifications/resources/updated", stage, m["method"])
	}
	params, ok := m["params"].(map[string]any)
	if !ok {
		t.Fatalf("%s 通知 params 缺失或非对象: %v", stage, m["params"])
	}
	if uri, _ := params["uri"].(string); uri != panelResourceURI {
		t.Errorf("%s 通知 uri = %q, want %q", stage, uri, panelResourceURI)
	}
}

// drainNotifications 窗口期内收集全部通知行（stopAfter=窗口），返回条数。
func (ss *stdioSession) drainNotifications(window time.Duration) int {
	n := 0
	deadline := time.Now().Add(window)
	for {
		line, ok := ss.readLine("drain", time.Until(deadline))
		if !ok {
			return n
		}
		var m map[string]any
		if json.Unmarshal([]byte(strings.TrimRight(line, "\n")), &m) != nil {
			continue
		}
		if _, isNote := m["method"]; isNote {
			n++
		}
	}
}

// assertNoLines 窗口期内零任何行（退订后停推送断言面）。
func (ss *stdioSession) assertNoLines(t *testing.T, stage string, window time.Duration) {
	t.Helper()
	if line, ok := ss.readLine(stage, window); ok {
		t.Fatalf("%s 窗口期内出现意外行: %s", stage, line)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 轮询源注入夹具
// ─────────────────────────────────────────────────────────────────────────────

// newPollingServer 面板资源+注入式轮询源服务端（content=resources/read 契约文本）。
func newPollingServer(content string, poller *ChangePoller) *Server {
	return NewServer("v-test", BuildTools(&ToolDeps{}),
		WithPanelResource(PanelResourceDescriptor(), content),
		WithChangePoller(poller))
}

// digestCounter 可编程摘要源：mode=false 恒失败（退避/噪音测试）；mode=true 返回
// 恒定摘要或每次自增摘要（changed=true 模拟板上态持续变更）。全原子字段=轮询
// goroutine 与测试主协程并发安全。
type digestCounter struct {
	calls   atomic.Int64
	fail    atomic.Bool
	changed atomic.Bool
}

func (d *digestCounter) digest(context.Context) (string, error) {
	d.calls.Add(1)
	if d.fail.Load() {
		return "", fmt.Errorf("连接拒绝（注入式不可达）")
	}
	if d.changed.Load() {
		return fmt.Sprintf("digest-%d", d.calls.Load()), nil
	}
	return "digest-const", nil
}

// ─────────────────────────────────────────────────────────────────────────────
// ① resources 协议面：list/read/subscribe/unsubscribe
// ─────────────────────────────────────────────────────────────────────────────

// TestResourcesListAndRead resources/list+read 契约面：list 返回面板资源（uri/
// name/mimeType 恰值）；read 命中面板=contents 恰一元素（uri/mimeType/text=
// 注入内容=embed 源契约）；未知 uri 与缺 uri 参数=-32602（spec 口径：不存在归
// invalid params）；未装配资源面的服务端 list 返回空数组（非 null）。
func TestResourcesListAndRead(t *testing.T) {
	content := "<!doctype html><html><body>aiteam panel</body></html>"
	s := newPollingServer(content, nil)
	out, diag, code := runServe(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"ui://aiteam/panel.html"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"ui://other/missing.html"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/read"}`,
	)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0（stderr: %q）", code, diag)
	}
	lines := nonEmptyLines(out)
	if len(lines) != 4 {
		t.Fatalf("响应行数 = %d, want 4（stdout: %q）", len(lines), out)
	}

	// list：恰一面板资源，三键契约值。
	m := decodeLine(t, lines[0])
	wantResponseShape(t, m, 1)
	res, _ := m["result"].(map[string]any)
	resources, ok := res["resources"].([]any)
	if !ok || len(resources) != 1 {
		t.Fatalf("resources = %v, want 恰一元素", res["resources"])
	}
	r0, _ := resources[0].(map[string]any)
	if r0["uri"] != panelResourceURI {
		t.Errorf("uri = %v, want %v", r0["uri"], panelResourceURI)
	}
	if r0["name"] != panelResourceName {
		t.Errorf("name = %v, want %v", r0["name"], panelResourceName)
	}
	if r0["mimeType"] != panelResourceMIME {
		t.Errorf("mimeType = %v, want %v（spec 契约字面）", r0["mimeType"], panelResourceMIME)
	}

	// read 命中：contents 恰一元素，text=注入内容（=embed 源全文契约）。
	m = decodeLine(t, lines[1])
	wantResponseShape(t, m, 2)
	res, _ = m["result"].(map[string]any)
	contents, ok := res["contents"].([]any)
	if !ok || len(contents) != 1 {
		t.Fatalf("contents = %v, want 恰一元素", res["contents"])
	}
	c0, _ := contents[0].(map[string]any)
	if c0["uri"] != panelResourceURI {
		t.Errorf("contents[0].uri = %v, want %v", c0["uri"], panelResourceURI)
	}
	if c0["mimeType"] != panelResourceMIME {
		t.Errorf("contents[0].mimeType = %v, want %v", c0["mimeType"], panelResourceMIME)
	}
	if c0["text"] != content {
		t.Errorf("contents[0].text = %v, want embed 源全文 %q", c0["text"], content)
	}

	// read 未知 uri / 缺 uri 参数：-32602（invalid params）。
	for i, line := range lines[2:] {
		m := decodeLine(t, line)
		wantResponseShape(t, m, float64(i+3))
		er, ok := m["error"].(map[string]any)
		if !ok || er["code"] != float64(codeInvalidParams) {
			t.Errorf("resources/read 非法面 #%d = %v, want -32602", i+3, m["error"])
		}
	}
}

// TestResourcesListEmptyWithoutPanel 未装配面板资源（Phase 2 形态 NewServer）：
// resources/list 返回空数组非 null、read 恒 -32602（资源面为空但方法已知）。
func TestResourcesListEmptyWithoutPanel(t *testing.T) {
	out, _, code := runServe(t, NewServer("v-test", BuildTools(&ToolDeps{})),
		`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"ui://aiteam/panel.html"}}`,
	)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	lines := nonEmptyLines(out)
	if len(lines) != 2 {
		t.Fatalf("响应行数 = %d, want 2", len(lines))
	}
	if !strings.Contains(lines[0], `"resources":[]`) {
		t.Errorf("list = %s, want 含空数组 resources:[]（nil 不得序列化为 null）", lines[0])
	}
	m := decodeLine(t, lines[1])
	if er, ok := m["error"].(map[string]any); !ok || er["code"] != float64(codeInvalidParams) {
		t.Errorf("read = %v, want -32602", m["error"])
	}
}

// TestInitializeDeclaresResourcesSubscribe 握手能力声明：capabilities 增
// resources 段且恰 {subscribe:true}（缺此声明宿主订阅即抛
// McpResourceSubscribeUnsupportedError——探证 §一.2）。
func TestInitializeDeclaresResourcesSubscribe(t *testing.T) {
	out, _, code := runServe(t, newPollingServer("x", nil),
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	m := decodeLine(t, nonEmptyLines(out)[0])
	res, _ := m["result"].(map[string]any)
	caps, _ := res["capabilities"].(map[string]any)
	rc, ok := caps["resources"].(map[string]any)
	if !ok {
		t.Fatalf("capabilities 缺 resources 段: %v", caps)
	}
	if v, ok := rc["subscribe"].(bool); !ok || !v {
		t.Errorf("capabilities.resources = %v, want {subscribe:true}", rc)
	}
	if len(rc) != 1 {
		t.Errorf("capabilities.resources = %v, want 恰 subscribe 一键", rc)
	}
}

// TestResourcesSubscribeUnsubscribeProtocol subscribe/unsubscribe 协议面：合法
// uri 订阅/退订=空 result {}；未知 uri=-32602；缺 uri 参数=-32602；重复退订幂
// 等（宿主页面销毁可能逐 uri 多次退订）。
func TestResourcesSubscribeUnsubscribeProtocol(t *testing.T) {
	ss := startStdioSession(t, newPollingServer("x", nil))
	if m, _ := ss.rpc(t, "subscribe", 1, "resources/subscribe", `{"uri":"ui://aiteam/panel.html"}`); m == nil {
		t.Fatal("subscribe 无响应")
	} else if res, ok := m["result"].(map[string]any); !ok || len(res) != 0 {
		t.Errorf("subscribe result = %v, want 空对象 {}", m["result"])
	}
	if m, _ := ss.rpc(t, "unsubscribe", 2, "resources/unsubscribe", `{"uri":"ui://aiteam/panel.html"}`); m == nil {
		t.Fatal("unsubscribe 无响应")
	} else if res, ok := m["result"].(map[string]any); !ok || len(res) != 0 {
		t.Errorf("unsubscribe result = %v, want 空对象 {}", m["result"])
	}
	// 幂等：未订阅 uri 再退订仍成功空 result。
	if m, _ := ss.rpc(t, "unsubscribe-idem", 3, "resources/unsubscribe", `{"uri":"ui://aiteam/panel.html"}`); m == nil {
		t.Fatal("幂等退订无响应")
	}
	// 未知 uri / 缺参数：-32602。
	for _, tc := range []struct {
		stage, params string
	}{
		{"subscribe 未知 uri", `{"uri":"ui://other/x"}`},
		{"subscribe 缺 uri", `{}`},
		{"unsubscribe 未知 uri", `{"uri":"ui://other/x"}`},
	} {
		method := "resources/subscribe"
		if strings.HasPrefix(tc.stage, "unsubscribe") {
			method = "resources/unsubscribe"
		}
		m, _ := ss.rpc(t, tc.stage, 10, method, tc.params)
		er, ok := m["error"].(map[string]any)
		if !ok || er["code"] != float64(codeInvalidParams) {
			t.Errorf("%s = %v, want -32602", tc.stage, m["error"])
		}
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// ② 订阅推送两源（diff 注入式模拟：serve 摘要变更/events 文件变更）
// ─────────────────────────────────────────────────────────────────────────────

// TestSubscribeEmitsOnServeDigestChange serve 摘要变更源：订阅后基线即订阅时刻
// 状态，板上态持续变更（注入式每轮自增摘要）→ 窗口期内收 notifications/
// resources/updated 且 params.uri=面板 uri。
func TestSubscribeEmitsOnServeDigestChange(t *testing.T) {
	dc := &digestCounter{}
	dc.changed.Store(true)
	poller := &ChangePoller{Interval: testPollInterval, MaxBackoff: 10 * testPollInterval, ServeDigest: dc.digest}
	ss := startStdioSession(t, newPollingServer("<html>t</html>", poller))
	ss.rpc(t, "initialize", 1, "initialize", `{"protocolVersion":"2025-06-18"}`)
	_, notes := ss.rpc(t, "subscribe", 2, "resources/subscribe", `{"uri":"ui://aiteam/panel.html"}`)
	for _, n := range notes {
		wantNotification(t, "订阅途中早到通知", n)
	}
	// 窗口收通知：多轮变更→多条通知，至少一条且 uri 恰等。
	got := ss.drainNotifications(40 * testPollInterval)
	if got == 0 {
		t.Fatalf("订阅后 %v 窗口零通知（serve 摘要 diff 推送失灵；diag: %q）",
			40*testPollInterval, ss.diag.String())
	}
	t.Logf("PASS serve 摘要变更源：窗口内通知 %d 条", got)
}

// TestSubscribeEmitsOnEventsFileChange events 文件变更源：订阅后基线=当时文件
// 签名；追加一行（mtime+size 变更）→ 收通知；未变更窗口零通知（防每轮误推）。
func TestSubscribeEmitsOnEventsFileChange(t *testing.T) {
	dir := t.TempDir()
	evPath := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(evPath, []byte(`{"ts":"T1","tool":"Edit"}`+"\n"), 0o644); err != nil {
		t.Fatalf("写事件夹具失败: %v", err)
	}
	resolved := false
	poller := &ChangePoller{
		Interval:   testPollInterval,
		MaxBackoff: 10 * testPollInterval,
		EventsPath: func() (string, bool) { resolved = true; return evPath, true },
	}
	ss := startStdioSession(t, newPollingServer("<html>t</html>", poller))
	ss.rpc(t, "initialize", 1, "initialize", `{"protocolVersion":"2025-06-18"}`)
	ss.rpc(t, "subscribe", 2, "resources/subscribe", `{"uri":"ui://aiteam/panel.html"}`)

	// 基线后无变更窗口：零通知（EventsPath 已被轮询取用=基线已建立）。
	deadline := time.Now().Add(40 * testPollInterval)
	for time.Now().Before(deadline) && !resolved {
		time.Sleep(testPollInterval)
	}
	if !resolved {
		t.Fatalf("订阅后 EventsPath 从未被轮询取用（事件源未接入）")
	}
	ss.assertNoLines(t, "无变更窗口", 15*testPollInterval)

	// 追加一行=签名变更 → 通知必达。
	f, err := os.OpenFile(evPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("追加事件失败: %v", err)
	}
	if _, err := f.WriteString(`{"ts":"T2","tool":"Bash"}` + "\n"); err != nil {
		t.Fatalf("追加事件写入失败: %v", err)
	}
	_ = f.Close()
	got := ss.drainNotifications(40 * testPollInterval)
	if got == 0 {
		t.Fatalf("events 变更后零通知（mtime+size diff 推送失灵；diag: %q）", ss.diag.String())
	}
	t.Logf("PASS events 变更源：追加后通知 %d 条", got)
}

// ─────────────────────────────────────────────────────────────────────────────
// ③ 有状态化五点（点5 在 paneltools_test.go：板上态工具拒 project/column 覆盖）
// ─────────────────────────────────────────────────────────────────────────────

// TestUnsubscribeStopsPolling 点1 退订停轮询：订阅期间轮询在跑（digest 调用
// 持续增长）；末个 unsubscribe 后轮询停（调用数冻结+零新通知+内部句柄清空）
// ——「无订阅者不起轮询」在面板关掉后仍成立。
func TestUnsubscribeStopsPolling(t *testing.T) {
	dc := &digestCounter{}
	poller := &ChangePoller{Interval: testPollInterval, MaxBackoff: 10 * testPollInterval, ServeDigest: dc.digest}
	ss := startStdioSession(t, newPollingServer("x", poller))
	ss.rpc(t, "initialize", 1, "initialize", `{"protocolVersion":"2025-06-18"}`)
	ss.rpc(t, "subscribe", 2, "resources/subscribe", `{"uri":"ui://aiteam/panel.html"}`)

	// 等轮询至少跑过两轮（基线+1）。
	deadline := time.Now().Add(40 * testPollInterval)
	for time.Now().Before(deadline) && dc.calls.Load() < 2 {
		time.Sleep(testPollInterval)
	}
	if dc.calls.Load() < 2 {
		t.Fatalf("订阅后轮询未起（digest 调用 %d 次）", dc.calls.Load())
	}
	ss.rpc(t, "unsubscribe", 3, "resources/unsubscribe", `{"uri":"ui://aiteam/panel.html"}`)
	if ss.srv.pollRunning() {
		t.Fatalf("末个退订后轮询句柄未清（pollRunning=true）")
	}
	frozen := dc.calls.Load()
	ss.assertNoLines(t, "退订后窗口", 15*testPollInterval)
	if got := dc.calls.Load(); got != frozen {
		t.Errorf("退订后 digest 调用数继续增长: %d -> %d（退订未停轮询）", frozen, got)
	}
	t.Logf("PASS 点1：退订冻结于 %d 次调用且窗口零行", frozen)
}

// lineRecorder out 逐 Write 记录器（点2）：每条协议消息恰一次 Write 且恰一整行
// ——互斥缺失时半行/混行在此暴露；recorder 自身加锁（go test -race 下双保险，
// 主校验对象是 server 的 stdout 写互斥）。
type lineRecorder struct {
	mu    sync.Mutex
	lines []string
	bad   []string
}

func (r *lineRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := string(p)
	if strings.Count(s, "\n") != 1 || !strings.HasSuffix(s, "\n") {
		r.bad = append(r.bad, s)
	}
	r.lines = append(r.lines, s)
	return len(p), nil
}

// TestConcurrentStdoutWritesMutuallyExclusive 点2 stdout 写互斥：主循环持续应
// 答 ping 与后台轮询持续推通知并发写同一 out——全部产出恰整行且为合法 JSON
// 消息（无半行/混行；-race 下另验数据竞争互斥）。
func TestConcurrentStdoutWritesMutuallyExclusive(t *testing.T) {
	dc := &digestCounter{}
	dc.changed.Store(true)
	poller := &ChangePoller{Interval: testPollInterval, MaxBackoff: 10 * testPollInterval, ServeDigest: dc.digest}
	s := newPollingServer("x", poller)

	inR, inW := io.Pipe()
	rec := &lineRecorder{}
	diag := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	codeCh := make(chan int, 1)
	go func() { codeCh <- s.Serve(ctx, inR, rec, diag) }()
	t.Cleanup(func() { cancel(); _ = inW.Close() })

	// 握手+订阅起轮询（无订阅不起轮询——先订阅才有通知流可与响应流交织）。
	for _, line := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/subscribe","params":{"uri":"ui://aiteam/panel.html"}}`,
	} {
		if _, err := fmt.Fprintf(inW, line+"\n"); err != nil {
			t.Fatalf("写握手失败: %v", err)
		}
	}

	// 写端带节奏洪泛 ping（2ms/发×300=600ms 窗口，与 10ms 轮询拍强制交织——
	// 瞬发洪泛会在首个轮询拍前跑完，无交织面可断言）。
	floodDone := make(chan struct{})
	go func() {
		defer close(floodDone)
		for i := 0; i < 300; i++ {
			if _, err := fmt.Fprintf(inW, `{"jsonrpc":"2.0","id":%d,"method":"ping"}`+"\n", 1000+i); err != nil {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()

	<-floodDone
	// 尾窗：收尾拍在途通知落盘（poller 与洪泛并发，最后几拍的通知异步到达）。
	time.Sleep(10 * testPollInterval)
	cancel()
	_ = inW.Close()

	if n := len(rec.bad); n != 0 {
		t.Fatalf("点2 互斥破防：%d 次非整行 Write（首例 %q）", n, rec.bad[0])
	}
	resp, notes := 0, 0
	for _, l := range rec.snapshot() {
		var m map[string]any
		if err := json.Unmarshal([]byte(strings.TrimRight(l, "\n")), &m); err != nil {
			t.Fatalf("非合法 JSON 行: %q", l)
		}
		if _, ok := m["method"]; ok {
			notes++
			wantNotification(t, "并发流通知", m)
		} else {
			resp++
		}
	}
	if resp == 0 || notes == 0 {
		t.Fatalf("并发流未成形：响应 %d 行/通知 %d 行（夹具失灵）", resp, notes)
	}
	t.Logf("PASS 点2：响应 %d 行+通知 %d 行全整行合法 JSON", resp, notes)
}

func (r *lineRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.lines)
}

func (r *lineRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.lines...)
}

// TestPollerLifecycleFourExits 点3 goroutine 生命周期四口全清：
// (a) 启动=首个 subscribe；(b) 停止=末个 unsubscribe；(c) ctx 取消→轮询 goroutine
// 即刻退（主环尚在读阻塞也不拖挂）；(d) EOF 收场→Serve 返回前 defer 收清轮询。
func TestPollerLifecycleFourExits(t *testing.T) {
	newDeps := func(t *testing.T) (*stdioSession, *digestCounter) {
		t.Helper()
		dc := &digestCounter{}
		poller := &ChangePoller{Interval: testPollInterval, MaxBackoff: 10 * testPollInterval, ServeDigest: dc.digest}
		ss := startStdioSession(t, newPollingServer("x", poller))
		ss.rpc(t, "initialize", 1, "initialize", `{"protocolVersion":"2025-06-18"}`)
		return ss, dc
	}

	t.Run("a 启动=首个subscribe", func(t *testing.T) {
		ss, _ := newDeps(t)
		if ss.srv.pollRunning() {
			t.Fatalf("订阅前轮询不应在跑")
		}
		ss.rpc(t, "subscribe", 2, "resources/subscribe", `{"uri":"ui://aiteam/panel.html"}`)
		if !ss.srv.pollRunning() {
			t.Fatalf("首个 subscribe 后轮询未启动")
		}
	})

	t.Run("b 停止=末个unsubscribe", func(t *testing.T) {
		ss, _ := newDeps(t)
		ss.rpc(t, "subscribe", 2, "resources/subscribe", `{"uri":"ui://aiteam/panel.html"}`)
		ss.rpc(t, "unsubscribe", 3, "resources/unsubscribe", `{"uri":"ui://aiteam/panel.html"}`)
		if ss.srv.pollRunning() {
			t.Fatalf("末个 unsubscribe 后轮询未停")
		}
	})

	t.Run("c ctx取消轮询即退", func(t *testing.T) {
		ss, dc := newDeps(t)
		ss.rpc(t, "subscribe", 2, "resources/subscribe", `{"uri":"ui://aiteam/panel.html"}`)
		if !ss.srv.pollRunning() {
			t.Fatalf("订阅后轮询未启动")
		}
		ss.cancel() // 只取消 ctx，不关 stdin（主环仍阻塞在 read）
		done := ss.srv.pollDoneChan()
		if done == nil {
			t.Fatalf("pollDone 句柄缺失")
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("ctx 取消后轮询 goroutine 3s 未退（ctx 取消口失灵）")
		}
		// stdin 关闭后主环 EOF 收场，句柄清空退 0。
		_ = ss.inW.Close()
		select {
		case code := <-ss.code:
			if code != 0 {
				t.Errorf("主环退出码 = %d, want 0", code)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("ctx 取消+EOF 后主环 3s 未退")
		}
		if ss.srv.pollRunning() {
			t.Errorf("收场后 pollRunning=true（句柄未清）")
		}
		if dc.calls.Load() < 1 {
			t.Errorf("轮询从未执行过（夹具失灵）")
		}
	})

	t.Run("d EOF收场收清轮询", func(t *testing.T) {
		ss, _ := newDeps(t)
		ss.rpc(t, "subscribe", 2, "resources/subscribe", `{"uri":"ui://aiteam/panel.html"}`)
		if !ss.srv.pollRunning() {
			t.Fatalf("订阅后轮询未启动")
		}
		_ = ss.inW.Close() // stdin EOF=宿主正常收场
		select {
		case code := <-ss.code:
			if code != 0 {
				t.Errorf("EOF 退出码 = %d, want 0", code)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("EOF 后主环 3s 未退（EOF 收场口失灵）")
		}
		if ss.srv.pollRunning() {
			t.Errorf("EOF 收场后 pollRunning=true（defer stopPoller 失灵）")
		}
	})
}

// TestServeUnreachableBackoffAndNoiseControl 点4 serve 不可达：轮询指数退避
// （调用数远低于无退避基线）+stderr 噪音控制（失败态只一行诊断，恢复再一行，
// 不逐轮刷屏）+不可达期间零误推（摘要失败不入 diff）。
func TestServeUnreachableBackoffAndNoiseControl(t *testing.T) {
	dc := &digestCounter{}
	dc.fail.Store(true)
	poller := &ChangePoller{Interval: testPollInterval, MaxBackoff: 8 * testPollInterval, ServeDigest: dc.digest}
	ss := startStdioSession(t, newPollingServer("x", poller))
	ss.rpc(t, "initialize", 1, "initialize", `{"protocolVersion":"2025-06-18"}`)
	ss.rpc(t, "subscribe", 2, "resources/subscribe", `{"uri":"ui://aiteam/panel.html"}`)

	// 失败相位 ~30*interval：无退避≈30 次调用；指数退避 10→20→40→80→80…≈6 次。
	time.Sleep(30 * testPollInterval)
	failCalls := dc.calls.Load()
	if failCalls < 2 || failCalls > 15 {
		t.Errorf("失败相位调用数 = %d, want 2~15（指数退避生效域；无退避≈30）", failCalls)
	}
	diagLines := strings.Count(strings.TrimSpace(ss.diag.String()), "\n") + b2l(strings.TrimSpace(ss.diag.String()) != "")
	if diagLines != 1 {
		t.Errorf("失败相位 stderr 诊断行数 = %d, want 1（噪音控制：状态切换恰一行，不逐轮刷屏）\ndiag: %q",
			diagLines, ss.diag.String())
	}
	if got := ss.drainNotifications(1 * testPollInterval); got != 0 {
		t.Errorf("不可达相位误推 %d 条通知（摘要失败不得入 diff）", got)
	}

	// 恢复相位：退避复位（调用加速）+恢复诊断恰一行（共 2）。
	dc.fail.Store(false)
	time.Sleep(30 * testPollInterval)
	recoverCalls := dc.calls.Load()
	if recoverCalls-failCalls < 2 {
		t.Errorf("恢复相位调用增量 = %d, want ≥2（退避复位）", recoverCalls-failCalls)
	}
	diagLines = strings.Count(strings.TrimSpace(ss.diag.String()), "\n") + b2l(strings.TrimSpace(ss.diag.String()) != "")
	if diagLines != 2 {
		t.Errorf("恢复后 stderr 诊断总行数 = %d, want 2（失败 1+恢复 1）\ndiag: %q", diagLines, ss.diag.String())
	}
	t.Logf("PASS 点4：失败相位 %d 次调用/1 行诊断，恢复后共 %d 次/2 行诊断", failCalls, recoverCalls)
}

func b2l(b bool) int {
	if b {
		return 1
	}
	return 0
}

// TestEventsSignatureEventsSourceDisabled EventsPath 未命中（false）=事件源禁
// 用：签名恒空串，事件面不参与 diff（缺省=空禁用事件源轮询口径）。
func TestEventsSignatureEventsSourceDisabled(t *testing.T) {
	poller := &ChangePoller{
		Interval:   testPollInterval,
		MaxBackoff: 10 * testPollInterval,
		EventsPath: func() (string, bool) { return "", false },
	}
	ss := startStdioSession(t, newPollingServer("x", poller))
	ss.rpc(t, "initialize", 1, "initialize", `{"protocolVersion":"2025-06-18"}`)
	ss.rpc(t, "subscribe", 2, "resources/subscribe", `{"uri":"ui://aiteam/panel.html"}`)
	ss.assertNoLines(t, "事件源禁用窗口", 20*testPollInterval)
}

// TestServeDigestFixtureSanity httptest 真 serve 面 sanity：ServeDigest 走
// ToolDeps 真客户端（Phase 2 client 语义）拉 #17+#10 投影——为 paneltools_test
// 的 digest 契约测试供底（本测试锁定注入点连线不为 nil）。
func TestServeDigestFixtureSanity(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch r.URL.Path {
		case "/api/v1/status":
			fmt.Fprintf(w, `{"data":{"generated_at":"T","projects":[{"code":"proj-a","columns":[{"code":"05",`+
				`"mailboxes":[{"role":"executor","pending":2,"position":3,"sentinel":"alive","latest":{"seq":5,"level":"normal","created_at":"T"}}]}],`+
				`"sessions":[{"name":"sess","alive":true,"unread_mailbox":2,"unread_dialog":1}]}]},"block_unreceipted":[]}`)
		case "/api/v1/mailbox":
			fmt.Fprintf(w, `{"data":{"mailbox_position":3,"dialog_position":2,"messages":[{"seq":5,"kind":"direct"}]}}`)
		default:
			t.Errorf("意外路径 %q", r.URL.Path)
		}
	}))
	defer ts.Close()

	deps := newToolDeps(t, ts.URL)
	sig1, err := deps.ServeDigest(context.Background())
	if err != nil {
		t.Fatalf("ServeDigest 失败: %v", err)
	}
	sig2, err := deps.ServeDigest(context.Background())
	if err != nil {
		t.Fatalf("ServeDigest 二次失败: %v", err)
	}
	if sig1 == "" || sig1 != sig2 {
		t.Errorf("恒定状态两次摘要应相同且非空: %q vs %q", sig1, sig2)
	}
	if hits.Load() < 2 {
		t.Errorf("serve 命中 %d 次, want ≥2（status+mailbox 两源）", hits.Load())
	}
}

// TestPollIntervalOverride M-52 P3①（task-m54-watch-enhance T5）：轮询间隔测试
// 窄门——PollIntervalOverride 非零值时生产装配 NewChangePoller 采用注入值（直调
// 链全环测试注入短间隔观测真拍推送，测试时长收敛）；零值=defaultPollInterval
// 生产默认零变化（红线）。
func TestPollIntervalOverride(t *testing.T) {
	old := PollIntervalOverride
	PollIntervalOverride = testPollInterval
	t.Cleanup(func() { PollIntervalOverride = old })

	p := NewChangePoller(&ToolDeps{})
	if p.Interval != testPollInterval {
		t.Errorf("Override 生效时 Interval = %v，期望 %v（测试窄门注入）", p.Interval, testPollInterval)
	}

	PollIntervalOverride = 0
	p2 := NewChangePoller(&ToolDeps{})
	if p2.Interval != defaultPollInterval {
		t.Errorf("零值时 Interval = %v，期望生产默认 %v（零变化红线）", p2.Interval, defaultPollInterval)
	}
}

// TestServeUnreachableDiagNoAddress M-52 P3④：退避诊断行不含目标地址——
// UnreachableError.Error() 含 server=<addr>（CLI stderr 面定位连接问题需要它），
// MCP stderr 诊断同源透传即泄漏宿主环境地址面；轮询诊断收敛为类别短语（脱敏
// 口径同源），其余错误类型（JSON 解析错等）原样透传不受影响。
func TestServeUnreachableDiagNoAddress(t *testing.T) {
	poller := &ChangePoller{Interval: testPollInterval, MaxBackoff: 8 * testPollInterval,
		ServeDigest: func(context.Context) (string, error) {
			return "", &client.UnreachableError{Err: errors.New("connection refused"), ServerAddr: "http://secret-host-m52:9999"}
		}}
	ss := startStdioSession(t, newPollingServer("x", poller))
	ss.rpc(t, "initialize", 1, "initialize", `{"protocolVersion":"2025-06-18"}`)
	ss.rpc(t, "subscribe", 2, "resources/subscribe", `{"uri":"ui://aiteam/panel.html"}`)

	time.Sleep(5 * testPollInterval)
	diag := ss.diag.String()
	if diag == "" {
		t.Fatal("失败相位无诊断行（退避诊断未触发）")
	}
	if strings.Contains(diag, "secret-host-m52") {
		t.Errorf("退避诊断泄漏目标地址:\n%s", diag)
	}
}
