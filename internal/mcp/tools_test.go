package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"aiteam/internal/client"
)

// internal/mcp 四工具面测试（v0.5.2 Phase 2 T2，TDD 先红后绿）：tools/call 经
// 完整 Serve 循环驱动（协议+业务一体），httptest 假 serve 断言参数透传（身份
// 四头/query/请求体）与响应 text；本地校验面（缺必填/空正文/枚举外/超限/负
// limit/seq 缺省）= -32602 invalid params（不发网络请求）；身份默认值两态
// （server 启动默认 + 工具显式覆盖）。

// mcpDefaultIdentity 测试启动默认身份（ToolDeps 注入值）。
var mcpDefaultIdentity = client.Identity{
	Project: "proj-a", Column: "05", Session: "sess", Role: "executor",
}

// newToolDeps 构造指向 httptest 假 serve 的工具依赖。
func newToolDeps(t *testing.T, baseURL string) *ToolDeps {
	t.Helper()
	return &ToolDeps{
		Client:   client.NewClient(baseURL, "", mcpDefaultIdentity),
		Identity: mcpDefaultIdentity,
	}
}

// callTool 经完整 Serve 循环发起一次 tools/call，返回响应对象（id 恒 42）。
// 工具注册面=四模型工具+三面板工具全量（对齐 cli 生产装配形态——面板工具的
// tools/call 同一注册面可达）。argsJSON 为 arguments 对象原文（"" = 省略）。
func callTool(t *testing.T, deps *ToolDeps, name, argsJSON string) map[string]any {
	t.Helper()
	s := NewServer("v-test", append(BuildTools(deps), BuildPanelTools(deps)...))
	var params string
	if argsJSON == "" {
		params = fmt.Sprintf(`{"name":%q}`, name)
	} else {
		params = fmt.Sprintf(`{"name":%q,"arguments":%s}`, name, argsJSON)
	}
	out, diag, code := runServe(t, s,
		`{"jsonrpc":"2.0","id":42,"method":"tools/call","params":`+params+`}`)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0（stderr: %q）", code, diag)
	}
	lines := nonEmptyLines(out)
	if len(lines) != 1 {
		t.Fatalf("响应行数 = %d, want 1（stdout: %q）", len(lines), out)
	}
	m := decodeLine(t, lines[0])
	wantResponseShape(t, m, 42)
	return m
}

// wantToolResult 断言响应为成功形态（result.content[0].text，isError=want）并
// 返回 text。
func wantToolResult(t *testing.T, m map[string]any, wantIsError bool) string {
	t.Helper()
	if m["error"] != nil {
		t.Fatalf("得到协议级错误 %v, want result", m["error"])
	}
	res, ok := m["result"].(map[string]any)
	if !ok {
		t.Fatalf("result 缺失或非对象: %v", m["result"])
	}
	if got, ok := res["isError"].(bool); !ok || got != wantIsError {
		t.Errorf("isError = %v, want %v（result: %v）", res["isError"], wantIsError, res)
	}
	content, ok := res["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("content 缺失或非单元素数组: %v", res["content"])
	}
	c, ok := content[0].(map[string]any)
	if !ok {
		t.Fatalf("content[0] 非对象: %v", content[0])
	}
	if c["type"] != "text" {
		t.Errorf("content[0].type = %v, want text", c["type"])
	}
	text, _ := c["text"].(string)
	return text
}

// wantInvalidParams 断言响应为协议级 -32602（本地校验失败/未知工具）。
func wantInvalidParams(t *testing.T, m map[string]any) {
	t.Helper()
	er, ok := m["error"].(map[string]any)
	if !ok {
		t.Fatalf("得到 result %v, want error", m["result"])
	}
	if er["code"] != float64(-32602) {
		t.Errorf("error.code = %v, want -32602", er["code"])
	}
}

// stripIdentityLine 剥 T6 回显尾行（M-60 起 2xx 结果统一带换行 identity=…）——
// 既有「text 恰为…」断言聚焦业务面，回显行存在性归 tools_m60_test.go 专测。
func stripIdentityLine(text string) string {
	const echoKey = "\nidentity="
	if i := strings.LastIndex(text, echoKey); i >= 0 {
		return text[:i]
	}
	return text
}

// wantHeader 断言请求头身份值（身份四头透传面）。
func wantHeader(t *testing.T, r *http.Request, key, want string) {
	t.Helper()
	if got := r.Header.Get(key); got != want {
		t.Errorf("%s = %q, want %q", key, got, want)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// aiteam_status：单栏目观测（query 定位域+身份四头透传+响应原样 JSON）
// ─────────────────────────────────────────────────────────────────────────────

// TestStatusToolPassesIdentityAndPassesThrough status 走假 serve：断言 GET
// /api/v1/status query（mode=column+身份定位域）与身份四头（启动默认），响应
// data 原样透传为 text（isError=false）。
func TestStatusToolPassesIdentityAndPassesThrough(t *testing.T) {
	served := map[string]any{
		"generated_at": "2026-01-01T00:00:00Z",
		"projects":     []any{},
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/status" {
			t.Errorf("path = %q, want /api/v1/status", r.URL.Path)
		}
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		q := r.URL.Query()
		if q.Get("mode") != "column" || q.Get("project") != "proj-a" || q.Get("column") != "05" {
			t.Errorf("query = %v, want mode=column&project=proj-a&column=05", q)
		}
		wantHeader(t, r, "X-Aiteam-Project", "proj-a")
		wantHeader(t, r, "X-Aiteam-Column", "05")
		wantHeader(t, r, "X-Aiteam-Session", "sess")
		wantHeader(t, r, "X-Aiteam-Role", "executor")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprintf(w, `{"data":%s}`, mustJSON(served))
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_status", "{}")
	text := stripIdentityLine(wantToolResult(t, m, false))
	var got map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("text 非合法 JSON: %v（text: %q）", err, text)
	}
	if !reflect.DeepEqual(got, served) {
		t.Errorf("text = %v, want serve 原样 %v", got, served)
	}
}

// TestStatusToolExplicitLocatorOverrides status 显式传 project/column 覆盖默认
// 定位域，且身份头同步合并（project=p2 显式、session/role 落启动默认）。
func TestStatusToolExplicitLocatorOverrides(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("project") != "p2" || q.Get("column") != "06" {
			t.Errorf("query = %v, want project=p2&column=06（显式覆盖）", q)
		}
		wantHeader(t, r, "X-Aiteam-Project", "p2")
		wantHeader(t, r, "X-Aiteam-Column", "06")
		wantHeader(t, r, "X-Aiteam-Session", "sess")
		wantHeader(t, r, "X-Aiteam-Role", "executor")
		fmt.Fprintf(w, `{"data":{"generated_at":"T","projects":[]}}`)
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_status", `{"project":" p2 ","column":"06"}`)
	wantToolResult(t, m, false)
}

// ─────────────────────────────────────────────────────────────────────────────
// aiteam_send：direct 定向（POST #9 透传+结果行+本地校验面）
// ─────────────────────────────────────────────────────────────────────────────

// TestSendToolEndToEnd send 走假 serve：断言 POST /api/v1/messages 请求体
// （target direct 三键+level+body）与身份四头，响应 text=send OK seq=<N>
// 落格=<项目/栏目/角色>（结果行与 CLI 同源形态）。
func TestSendToolEndToEnd(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/messages" {
			t.Errorf("path = %q, want /api/v1/messages", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %q, want POST", r.Method)
		}
		wantHeader(t, r, "X-Aiteam-Project", "proj-a")
		wantHeader(t, r, "X-Aiteam-Column", "05")
		wantHeader(t, r, "X-Aiteam-Session", "sess")
		wantHeader(t, r, "X-Aiteam-Role", "executor")
		var body struct {
			Target map[string]any `json:"target"`
			Level  string         `json:"level"`
			Body   string         `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("请求体解析失败: %v", err)
		}
		want := map[string]any{"kind": "direct", "column": "05", "role": "controller"}
		if !reflect.DeepEqual(body.Target, want) {
			t.Errorf("target = %v, want %v", body.Target, want)
		}
		if body.Level != "normal" {
			t.Errorf("level = %q, want normal（缺省值）", body.Level)
		}
		if body.Body != "开工" {
			t.Errorf("body = %q, want 开工", body.Body)
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"data":{"seq":7,"created_at":"2026-01-01T00:00:00Z","level":"normal","kind":"direct"}}`)
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL),
		"aiteam_send", `{"to_role":"controller","body":"开工"}`)
	text := stripIdentityLine(wantToolResult(t, m, false))
	if text != "send OK seq=7 落格=proj-a/05/controller" {
		t.Errorf("text = %q, want %q", text, "send OK seq=7 落格=proj-a/05/controller")
	}
}

// TestSendToolExplicitIdentityAndToColumn send 显式身份四参+to_column 覆盖：
// 身份头合并透传、target.column=to_column 显式值、落格随显式域拼装。
func TestSendToolExplicitIdentityAndToColumn(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantHeader(t, r, "X-Aiteam-Project", "p2")
		wantHeader(t, r, "X-Aiteam-Column", "06")
		wantHeader(t, r, "X-Aiteam-Session", "s2")
		wantHeader(t, r, "X-Aiteam-Role", "r2")
		var body struct {
			Target map[string]any `json:"target"`
			Level  string         `json:"level"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Target["column"] != "07" || body.Target["role"] != "executor" {
			t.Errorf("target = %v, want column=07&role=executor", body.Target)
		}
		if body.Level != "important" {
			t.Errorf("level = %q, want important（显式传）", body.Level)
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"data":{"seq":9,"created_at":"T","level":"important","kind":"direct"}}`)
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_send",
		`{"project":"p2","column":"06","session":"s2","role":"r2","to_role":"executor","to_column":"07","level":"important","body":"x"}`)
	text := stripIdentityLine(wantToolResult(t, m, false))
	if text != "send OK seq=9 落格=p2/07/executor" {
		t.Errorf("text = %q, want %q", text, "send OK seq=9 落格=p2/07/executor")
	}
}

// TestSendToolValidationMissingToRole 缺 to_role = 本地校验 -32602（零网络——
// 假 serve 未被触达即无断言可触发；校验在 handler 内前置）。
func TestSendToolValidationMissingToRole(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Errorf("缺 to_role 不应发网络请求")
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_send", `{"body":"x"}`)
	wantInvalidParams(t, m)
}

// TestSendToolValidationBodyCases body 空串/纯空白/超 256KB 均本地 -32602
// （口径与 CLI readSendBody 同源：TrimSpace 判空、字节上限同 256KB）。
func TestSendToolValidationBodyCases(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Errorf("非法 body 不应发网络请求")
	}))
	defer ts.Close()
	deps := newToolDeps(t, ts.URL)

	for _, tc := range []struct{ name, args string }{
		{"body 空串", `{"to_role":"c","body":""}`},
		{"body 纯空白", `{"to_role":"c","body":"   "}`},
		{"body 缺键", `{"to_role":"c"}`},
		{"body 超 256KB", fmt.Sprintf(`{"to_role":"c","body":"%s"}`, strings.Repeat("x", 256<<10+1))},
		{"level 枚举外", `{"to_role":"c","body":"x","level":"urgent"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := callTool(t, deps, "aiteam_send", tc.args)
			wantInvalidParams(t, m)
		})
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// aiteam_poll：信箱+对话拉取（GET #10 query+limit 语义）
// ─────────────────────────────────────────────────────────────────────────────

// TestPollToolEndToEnd poll 走假 serve：断言 GET /api/v1/mailbox query
// （column/role/session 身份合并值+limit 缺省 500），响应 data 原样透传
// （对拍两侧都经 JSON 解码——数字统一 float64，避免 int64/float64 假差异）。
func TestPollToolEndToEnd(t *testing.T) {
	servedRaw := `{"mailbox_position":3,"dialog_position":2,"messages":[` +
		`{"seq":3,"kind":"direct","level":"normal","body":"hi",` +
		`"sender":{"session":"other","role":"controller","column":"05"},` +
		`"created_at":"2026-01-01T00:00:00Z"}]}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/mailbox" {
			t.Errorf("path = %q, want /api/v1/mailbox", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("column") != "05" || q.Get("role") != "executor" || q.Get("session") != "sess" {
			t.Errorf("query = %v, want column=05&role=executor&session=sess", q)
		}
		if q.Get("limit") != "500" {
			t.Errorf("limit = %q, want 500（CLI 缺省同源）", q.Get("limit"))
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprintf(w, `{"data":%s}`, servedRaw)
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_poll", "{}")
	text := stripIdentityLine(wantToolResult(t, m, false))
	var got, want map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("text 非合法 JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(servedRaw), &want); err != nil {
		t.Fatalf("夹具 JSON 非法: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("text = %v, want serve 原样 %v", got, want)
	}
}

// TestPollToolLimitCases limit 显式传（0=全量/正数）/负值本地 -32602（CLI
// 同源语义：0 合法透传，负值不发请求）。
func TestPollToolLimitCases(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := map[string]string{"0": "0", "7": "7"}
		if got := r.URL.Query().Get("limit"); got != want[got] {
			t.Errorf("limit = %q, 期望与请求一致", got)
		}
		fmt.Fprintf(w, `{"data":{"mailbox_position":0,"dialog_position":0,"messages":[]}}`)
	}))
	defer ts.Close()
	deps := newToolDeps(t, ts.URL)

	for _, args := range []string{`{"limit":0}`, `{"limit":7}`} {
		m := callTool(t, deps, "aiteam_poll", args)
		wantToolResult(t, m, false)
	}
	m := callTool(t, deps, "aiteam_poll", `{"limit":-1}`)
	wantInvalidParams(t, m)
}

// ─────────────────────────────────────────────────────────────────────────────
// aiteam_ack：位点推进（POST #11 query+seq 必填）
// ─────────────────────────────────────────────────────────────────────────────

// TestAckToolEndToEnd ack 走假 serve：断言 POST /api/v1/acks query（身份合并值
// +seq 透传），响应 text=OK position=<信箱位点>（与 CLI ack 输出同源形态）。
func TestAckToolEndToEnd(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/acks" {
			t.Errorf("path = %q, want /api/v1/acks", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %q, want POST", r.Method)
		}
		q := r.URL.Query()
		if q.Get("column") != "05" || q.Get("role") != "executor" || q.Get("session") != "sess" {
			t.Errorf("query = %v, want 身份合并值", q)
		}
		if q.Get("seq") != "42" {
			t.Errorf("seq = %q, want 42", q.Get("seq"))
		}
		fmt.Fprintf(w, `{"data":{"mailbox_position":42,"dialog_position":40}}`)
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_ack", `{"seq":42}`)
	text := stripIdentityLine(wantToolResult(t, m, false))
	if text != "OK position=42" {
		t.Errorf("text = %q, want %q", text, "OK position=42")
	}
}

// TestAckToolSeqRequired seq 缺失/0/非整数 = 本地 -32602（schema required+正
// 整数口径，零网络）。
func TestAckToolSeqRequired(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Errorf("非法 seq 不应发网络请求")
	}))
	defer ts.Close()
	deps := newToolDeps(t, ts.URL)

	for _, tc := range []struct{ name, args string }{
		{"seq 缺失", `{}`},
		{"seq=0", `{"seq":0}`},
		{"seq 非整数", `{"seq":"42"}`},
		{"seq 负值", `{"seq":-1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := callTool(t, deps, "aiteam_ack", tc.args)
			wantInvalidParams(t, m)
		})
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 分发面：未知工具/坏 arguments/契约外异常
// ─────────────────────────────────────────────────────────────────────────────

// TestUnknownToolInvalidParams 未知工具名 = -32602（MCP 规范：不存在的工具归
// invalid params）。
func TestUnknownToolInvalidParams(t *testing.T) {
	m := callTool(t, &ToolDeps{}, "aiteam_watch", `{}`)
	wantInvalidParams(t, m)
}

// TestToolCallBadArgumentsInvalidParams arguments 非 JSON 对象 = -32602（params
// 解析失败）。
func TestToolCallBadArgumentsInvalidParams(t *testing.T) {
	m := callTool(t, &ToolDeps{}, "aiteam_status", `"not-an-object"`)
	wantInvalidParams(t, m)
}

// TestToolCallHandlerContractError 契约外异常（handler 返回非 invalidParams
// error）= -32603 兜底（协议面单测：自装工具不走 BuildTools）。
func TestToolCallHandlerContractError(t *testing.T) {
	boom := errors.New("boom")
	s := NewServer("v-test", []Tool{{
		Name: "broken", Description: "d",
		InputSchema: map[string]any{"type": "object"},
		Handler: func(context.Context, map[string]any) (string, bool, error) {
			return "", false, boom
		},
	}})
	out, _, code := runServe(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"broken","arguments":{}}}`)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0", code)
	}
	m := decodeLine(t, nonEmptyLines(out)[0])
	er, ok := m["error"].(map[string]any)
	if !ok || er["code"] != float64(-32603) {
		t.Errorf("error = %v, want code -32603", m["error"])
	}
}

// mustJSON 紧凑序列化（测试夹具）。
func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// ─────────────────────────────────────────────────────────────────────────────
// T3 错误映射：serve 业务错（APIError）与不可达（UnreachableError）→
// isError:true + text=CLI fail 链路同源文案（非协议级 error 响应——调用模型
// 可读业务失败原因，会话不必因单工具失败中断）
// ─────────────────────────────────────────────────────────────────────────────

// TestSendToolServeErrorMapping404 send 撞 serve 404 project_not_found：
// isError=true + text=APIError.Error() 原文（CLI fail 链路同源文案，机器码透传）。
func TestSendToolServeErrorMapping404(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"error":{"code":"project_not_found","message":"身份挂靠项目 proj-x 不存在，请先 project register"}}`)
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_send", `{"to_role":"c","body":"x"}`)
	text := wantToolResult(t, m, true)
	want := "服务端错误（HTTP 404）project_not_found: 身份挂靠项目 proj-x 不存在，请先 project register"
	if text != want {
		t.Errorf("text = %q, want %q（CLI fail 链路同源文案）", text, want)
	}
}

// TestSendToolServeErrorMapping409AgentConflict send 撞 409 agent_conflict（一格
// 一人红线）：isError=true + 机器码/状态码语义透传。
func TestSendToolServeErrorMapping409AgentConflict(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, `{"error":{"code":"agent_conflict","message":"目标格已有存活会话 other@05"}}`)
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_send", `{"to_role":"executor","body":"x"}`)
	text := wantToolResult(t, m, true)
	for _, seg := range []string{"HTTP 409", "agent_conflict", "目标格已有存活会话 other@05"} {
		if !strings.Contains(text, seg) {
			t.Errorf("text = %q, 缺语义段 %q", text, seg)
		}
	}
}

// TestStatusToolServeErrorMappingColumnNotFound status 撞 404 column_not_found：
// isError=true + code/message 透传（非标准错误体兜底形态另测）。
func TestStatusToolServeErrorMappingColumnNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"error":{"code":"column_not_found","message":"栏目不存在: 05"}}`)
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_status", "{}")
	text := wantToolResult(t, m, true)
	if text != "服务端错误（HTTP 404）column_not_found: 栏目不存在: 05" {
		t.Errorf("text = %q, want 404 column_not_found 同源文案", text)
	}
}

// TestToolUnreachableErrorMapping serve 不可达（连接拒绝）：isError=true +
// text=UnreachableError.Error()（「服务不可达 <原因>（server=<addr>）」§4.1 形状，
// 与 CLI 退 3 文案同源）。status/poll/ack 四工具同一映射面，抽一工具锁定。
func TestToolUnreachableErrorMapping(t *testing.T) {
	ts := httptest.NewServer(http.NewServeMux())
	addr := ts.URL
	ts.Close() // 先起后关=确定性连接拒绝来源（cli closedServerAddr 同款）

	m := callTool(t, newToolDeps(t, addr), "aiteam_status", "{}")
	text := wantToolResult(t, m, true)
	if !strings.Contains(text, "服务不可达") || !strings.Contains(text, "server="+addr) {
		t.Errorf("text = %q, want 服务不可达+server=<addr> 形状", text)
	}
}

// TestStatusToolDescriptionWarnsIdentitySideEffect（P2-2，审查修复单）：
// aiteam_status 显式传 project/column 定位他栏时身份头随之变化=把本会话注册/
// 刷心跳进目标栏——description 必须带「身份声明兼投递落点」教学警示句（对齐
// cli/send.go --to-role 用法句），否则调用模型无从避开跨栏副作用。
func TestStatusToolDescriptionWarnsIdentitySideEffect(t *testing.T) {
	tools := BuildTools(&ToolDeps{})
	for _, tl := range tools {
		if tl.Name != "aiteam_status" {
			continue
		}
		if !strings.Contains(tl.Description, "身份声明兼投递落点") {
			t.Errorf("aiteam_status description 缺跨栏副作用警示句: %q", tl.Description)
		}
		return
	}
	t.Fatalf("tools 缺 aiteam_status（四工具装配面破坏）")
}

// TestPollToolExplicitIdentityOverrides（P3-9a，审查修复单）：poll 显式身份四参
// 覆盖——query（信箱域 column/role+对话域 session）与身份头同步合并（与
// status/send 同款 wantHeader 断言）。
func TestPollToolExplicitIdentityOverrides(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantHeader(t, r, "X-Aiteam-Project", "p2")
		wantHeader(t, r, "X-Aiteam-Column", "06")
		wantHeader(t, r, "X-Aiteam-Session", "s2")
		wantHeader(t, r, "X-Aiteam-Role", "r2")
		q := r.URL.Query()
		if q.Get("column") != "06" || q.Get("role") != "r2" || q.Get("session") != "s2" {
			t.Errorf("query = %v, want 显式覆盖值 column=06&role=r2&session=s2", q)
		}
		fmt.Fprintf(w, `{"data":{"mailbox_position":0,"dialog_position":0,"messages":[]}}`)
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_poll",
		`{"project":"p2","column":"06","session":"s2","role":"r2"}`)
	wantToolResult(t, m, false)
}

// TestAckToolExplicitIdentityOverrides（P3-9a，审查修复单）：ack 显式身份四参
// 覆盖——query（位点域 column/role+对话位点 session+seq）与身份头同步合并。
func TestAckToolExplicitIdentityOverrides(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantHeader(t, r, "X-Aiteam-Project", "p2")
		wantHeader(t, r, "X-Aiteam-Column", "06")
		wantHeader(t, r, "X-Aiteam-Session", "s2")
		wantHeader(t, r, "X-Aiteam-Role", "r2")
		q := r.URL.Query()
		if q.Get("column") != "06" || q.Get("role") != "r2" || q.Get("session") != "s2" || q.Get("seq") != "5" {
			t.Errorf("query = %v, want 显式覆盖值+seq=5", q)
		}
		fmt.Fprintf(w, `{"data":{"mailbox_position":5,"dialog_position":0}}`)
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_ack",
		`{"project":"p2","column":"06","session":"s2","role":"r2","seq":5}`)
	if text := stripIdentityLine(wantToolResult(t, m, false)); text != "OK position=5" {
		t.Errorf("text = %q, want %q", text, "OK position=5")
	}
}
