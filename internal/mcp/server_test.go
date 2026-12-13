package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// internal/mcp 协议层测试（v0.5.2 Phase 2 T1，TDD 先红后绿）：MCP stdio 传输
// 手写 JSON-RPC 2.0 三方法握手面（initialize 回显 / notifications/initialized
// 忽略 / tools/list 四工具结构）+ 畸形输入三分流（坏 JSON 行忽略+stderr 诊断 /
// 未知方法带 id=-32601 / 未知通知忽略）+ stdio 循环收场（EOF 退 0、空行静默）。
// 全部测试走注入式 IO（bytes.Buffer），零真实 stdin/stdout 依赖。

// newTestServer 测试服务端：版本串固定（initialize serverInfo 断言用），
// 工具面=T1 描述符（tools/list 结构断言用，Handler 未接线不影响协议面）。
func newTestServer() *Server {
	return NewServer("v-test", BuildTools(&ToolDeps{}))
}

// runServe 便捷驱动：多行输入（自动补尾换行）喂 Serve，返回 stdout 全文 /
// stderr 全文 / 退出码。行间以 \n 连接，末行补 \n 模拟真实 stdio 客户端。
func runServe(t *testing.T, s *Server, lines ...string) (string, string, int) {
	t.Helper()
	var out, diag bytes.Buffer
	code := s.Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, &diag)
	return out.String(), diag.String(), code
}

// decodeLine 单行响应解析为 JSON 对象（响应行必须恰一条合法 JSON）。
func decodeLine(t *testing.T, line string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("响应行非法 JSON %q: %v", line, err)
	}
	return m
}

// wantResponseShape 协议响应公共形状断言：jsonrpc=2.0 且 id 回显。
func wantResponseShape(t *testing.T, m map[string]any, wantID float64) {
	t.Helper()
	if m["jsonrpc"] != "2.0" {
		t.Errorf("jsonrpc = %v, want 2.0", m["jsonrpc"])
	}
	if id, ok := m["id"].(float64); !ok || id != wantID {
		t.Errorf("id = %v, want %v（回显请求 id）", m["id"], wantID)
	}
}

// TestInitializeEchoesProtocolVersion 握手①：initialize 响应回显客户端请求的
// protocolVersion，capabilities 声明 tools 面，serverInfo=name=aiteam+仓内版本。
func TestInitializeEchoesProtocolVersion(t *testing.T) {
	out, diag, code := runServe(t, newTestServer(),
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	if diag != "" {
		t.Errorf("stderr = %q, want 空（握手阶段零诊断）", diag)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 1 {
		t.Fatalf("响应行数 = %d, want 1（一问一答，无主动推送）", len(lines))
	}
	m := decodeLine(t, lines[0])
	wantResponseShape(t, m, 1)
	res, ok := m["result"].(map[string]any)
	if !ok {
		t.Fatalf("result 缺失或非对象: %v", m["result"])
	}
	if res["protocolVersion"] != "2025-06-18" {
		t.Errorf("protocolVersion = %v, want 回显 2025-06-18", res["protocolVersion"])
	}
	caps, ok := res["capabilities"].(map[string]any)
	if !ok {
		t.Fatalf("capabilities 缺失或非对象: %v", res["capabilities"])
	}
	if _, ok := caps["tools"]; !ok {
		t.Errorf("capabilities 缺 tools 键: %v", caps)
	}
	info, ok := res["serverInfo"].(map[string]any)
	if !ok {
		t.Fatalf("serverInfo 缺失或非对象: %v", res["serverInfo"])
	}
	if info["name"] != "aiteam" {
		t.Errorf("serverInfo.name = %v, want aiteam", info["name"])
	}
	if info["version"] != "v-test" {
		t.Errorf("serverInfo.version = %v, want v-test（仓内版本常量注入）", info["version"])
	}
}

// TestInitializeMissingProtocolVersion initialize 参数面缺 protocolVersion =
// 协议级 -32602 invalid params（坏 params 归 JSON-RPC error 响应，非 isError）。
func TestInitializeMissingProtocolVersion(t *testing.T) {
	out, _, code := runServe(t, newTestServer(),
		`{"jsonrpc":"2.0","id":7,"method":"initialize"}`)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	m := decodeLine(t, strings.TrimSpace(out))
	wantResponseShape(t, m, 7)
	er, ok := m["error"].(map[string]any)
	if !ok {
		t.Fatalf("error 缺失: %v", m)
	}
	if er["code"] != float64(-32602) {
		t.Errorf("error.code = %v, want -32602", er["code"])
	}
}

// TestInitializedNotificationIgnored 握手②：notifications/initialized 通知
// （无 id）收到不响应不报错——stdout 零输出、退 0。
func TestInitializedNotificationIgnored(t *testing.T) {
	out, diag, code := runServe(t, newTestServer(),
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	if out != "" {
		t.Errorf("stdout = %q, want 空（通知不响应）", out)
	}
	if diag != "" {
		t.Errorf("stderr = %q, want 空（通知不报错）", diag)
	}
}

// TestUnknownNotificationIgnored 未知通知（notifications/* 其他形态）同款忽略。
func TestUnknownNotificationIgnored(t *testing.T) {
	out, diag, code := runServe(t, newTestServer(),
		`{"jsonrpc":"2.0","method":"notifications/custom-thing","params":{"x":1}}`)
	if code != 0 || out != "" || diag != "" {
		t.Errorf("未知通知应零输出退 0：code=%d out=%q diag=%q", code, out, diag)
	}
}

// TestToolsListContainsFourTools 握手③：tools/list 返回恰四工具，各含
// name/description/inputSchema（type=object），名称为四工具契约面。
func TestToolsListContainsFourTools(t *testing.T) {
	out, _, code := runServe(t, newTestServer(),
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	m := decodeLine(t, strings.TrimSpace(out))
	wantResponseShape(t, m, 2)
	res, ok := m["result"].(map[string]any)
	if !ok {
		t.Fatalf("result 缺失或非对象: %v", m["result"])
	}
	tools, ok := res["tools"].([]any)
	if !ok {
		t.Fatalf("tools 缺失或非数组: %v", res["tools"])
	}
	if len(tools) != 4 {
		t.Fatalf("工具数 = %d, want 4（send/poll/ack/status）", len(tools))
	}
	wantNames := map[string]bool{
		"aiteam_send": false, "aiteam_poll": false, "aiteam_ack": false, "aiteam_status": false,
	}
	for _, raw := range tools {
		tl, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("工具元素非对象: %v", raw)
		}
		name, _ := tl["name"].(string)
		if _, seen := wantNames[name]; !seen {
			t.Errorf("意外工具名 %q", name)
			continue
		}
		wantNames[name] = true
		if desc, _ := tl["description"].(string); desc == "" {
			t.Errorf("%s 缺 description", name)
		}
		schema, ok := tl["inputSchema"].(map[string]any)
		if !ok {
			t.Errorf("%s inputSchema 缺失或非对象: %v", name, tl["inputSchema"])
			continue
		}
		if schema["type"] != "object" {
			t.Errorf("%s inputSchema.type = %v, want object", name, schema["type"])
		}
	}
	for name, seen := range wantNames {
		if !seen {
			t.Errorf("tools/list 缺四工具之一: %s", name)
		}
	}
}

// TestMalformedLineIgnoredWithDiag 畸形行：无法 JSON 解析 → 无法定位 id，忽略 +
// stderr 一行诊断；后续合法行照常应答（忽略不终结循环）。
func TestMalformedLineIgnoredWithDiag(t *testing.T) {
	out, diag, code := runServe(t, newTestServer(),
		`这不是 JSON`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 1 {
		t.Fatalf("响应行数 = %d, want 1（畸形行零响应）", len(lines))
	}
	m := decodeLine(t, lines[0])
	wantResponseShape(t, m, 3)
	if diag == "" {
		t.Errorf("stderr = 空, want 一行诊断")
	}
	if strings.Count(diag, "\n") > 1 {
		t.Errorf("stderr 诊断应单行: %q", diag)
	}
}

// TestUnknownMethodProtocolError JSON 可解析但 method 未知且带 id → -32601
// method not found（JSON-RPC error 响应，id 回显）。（Phase 3 T2 起 resources/
// 族已入方法面——未知方法样本换 prompts/list，仍锁 -32601 面。）
func TestUnknownMethodProtocolError(t *testing.T) {
	out, _, code := runServe(t, newTestServer(),
		`{"jsonrpc":"2.0","id":9,"method":"prompts/list"}`)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	m := decodeLine(t, strings.TrimSpace(out))
	wantResponseShape(t, m, 9)
	er, ok := m["error"].(map[string]any)
	if !ok {
		t.Fatalf("error 缺失: %v", m)
	}
	if er["code"] != float64(-32601) {
		t.Errorf("error.code = %v, want -32601", er["code"])
	}
	if msg, _ := er["message"].(string); msg == "" {
		t.Errorf("error.message 为空")
	}
}

// TestBlankLinesSkippedSilently 空白行非协议消息：静默跳过零诊断零响应。
func TestBlankLinesSkippedSilently(t *testing.T) {
	out, diag, code := runServe(t, newTestServer(), "", "   ", "\t")
	if code != 0 || out != "" || diag != "" {
		t.Errorf("空白行应静默：code=%d out=%q diag=%q", code, out, diag)
	}
}

// TestEOFExitsZero stdio 收场：stdin EOF → 退出码 0，零输出（服务端不主动发
// 任何消息）。末行无尾换行的残行也照常处理（ReadString EOF 携带数据语义）。
func TestEOFExitsZero(t *testing.T) {
	var out, diag bytes.Buffer
	s := newTestServer()
	if code := s.Serve(context.Background(), strings.NewReader(""), &out, &diag); code != 0 {
		t.Errorf("空 stdin 退出码 = %d, want 0", code)
	}
	if out.Len() != 0 || diag.Len() != 0 {
		t.Errorf("空 stdin 应零输出: out=%q diag=%q", out.String(), diag.String())
	}
	// 残行（无尾换行）作为合法末行处理。
	out.Reset()
	code := s.Serve(context.Background(),
		strings.NewReader(`{"jsonrpc":"2.0","id":5,"method":"tools/list"}`), &out, &diag)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	m := decodeLine(t, strings.TrimSpace(out.String()))
	wantResponseShape(t, m, 5)
}

// TestMultipleRequestsInOrder 多请求按序应答：逐行顺序处理，响应 id 与请求
// 一一对应且顺序保持。
func TestMultipleRequestsInOrder(t *testing.T) {
	out, _, code := runServe(t, newTestServer(),
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	lines := nonEmptyLines(out)
	if len(lines) != 2 {
		t.Fatalf("响应行数 = %d, want 2（通知不产生响应行）", len(lines))
	}
	if got := decodeLine(t, lines[0])["id"]; got != float64(1) {
		t.Errorf("首行响应 id = %v, want 1", got)
	}
	if got := decodeLine(t, lines[1])["id"]; got != float64(2) {
		t.Errorf("次行响应 id = %v, want 2", got)
	}
}

// nonEmptyLines 切出非空行（尾部换行剥离后的响应序列）。
func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// TestPingRespondsEmptyResult（P1-1，审查修复单）：MCP 规范（现行两版同文）ping
// 「MUST respond promptly with an empty response」——缺失时按字面校验的宿主判
// 连接 stale 反复重启。锁定：ping 带 id → result 恰空对象 {}，非 -32601。
func TestPingRespondsEmptyResult(t *testing.T) {
	out, diag, code := runServe(t, newTestServer(),
		`{"jsonrpc":"2.0","id":11,"method":"ping"}`)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	if diag != "" {
		t.Errorf("stderr = %q, want 空（ping 是合法方法零诊断）", diag)
	}
	lines := nonEmptyLines(out)
	if len(lines) != 1 {
		t.Fatalf("响应行数 = %d, want 1（stdout: %q）", len(lines), out)
	}
	m := decodeLine(t, lines[0])
	wantResponseShape(t, m, 11)
	res, ok := m["result"].(map[string]any)
	if !ok {
		t.Fatalf("result 缺失或非对象: %v（want 空对象 {}）", m["result"])
	}
	if len(res) != 0 {
		t.Errorf("result = %v, want 空对象 {}", res)
	}
}
