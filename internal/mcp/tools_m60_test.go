package mcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aiteam/internal/client"
	"aiteam/internal/types"
)

// M-60 Phase A（task-m60-bindings T3/T6）：MCP 四工具 _meta 通道四态解析链（A 案）
// +回显机械闸。四态：显式 arguments > _meta 绑定命中 > 启动默认回落（仅读面；
// 回落请求不携带凭据头、不触发绑定写入——防单份默认身份污染绑定表）> 硬错
// -32602。逐调用无状态解析（workspace 共享进程多窗安全——meta 经 ctx 注入，
// ToolHandler 签名零变）。绑定不中且有凭据头=serve 404 binding_not_found 透传
// （不回落默认——「换了个默认」禁，审查 P2-4）。回显契约：四工具 2xx 结果尾行
// identity=<p>/<c>/<s>/<r> (bound|declared)——来源优先取 serve 回显双响应头
// （T2 契约源），无回显头（回落态无凭据头）自标 declared。

// validMetaHostID 合法主会话 id 夹具（sess_<uuid> 41 位）。
const validMetaHostID = "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e"

// subagentMetaHostID 子代理会话 id 夹具（sess_subagent 前缀 56 位）。
const subagentMetaHostID = "sess_subagent_0123456789abcdef0123456789abcdef01234567"

// callToolMeta callTool 的 _meta 扩展：params 携带 _meta 对象原文（"" = 省略）。
func callToolMeta(t *testing.T, deps *ToolDeps, name, argsJSON, metaJSON string) map[string]any {
	t.Helper()
	s := NewServer("v-test", append(BuildTools(deps), BuildPanelTools(deps)...))
	var params string
	switch {
	case argsJSON != "" && metaJSON != "":
		params = fmt.Sprintf(`{"name":%q,"arguments":%s,"_meta":%s}`, name, argsJSON, metaJSON)
	case argsJSON != "":
		params = fmt.Sprintf(`{"name":%q,"arguments":%s}`, name, argsJSON)
	case metaJSON != "":
		params = fmt.Sprintf(`{"name":%q,"_meta":%s}`, name, metaJSON)
	default:
		params = fmt.Sprintf(`{"name":%q}`, name)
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

// metaServe httptest 假 serve 装配产物：Srv=服务端，Req=请求收件通道（每请求推一
// 个 *http.Request 供头断言）。
type metaServe struct {
	Srv *httptest.Server
	Req chan *http.Request
}

// newMetaServe 装配假 serve：respHeaders 注入响应头（回显双头模拟 serve 端），
// status/body 定响应状态码与响应体（零值=200+poll 同构空 data）。
func newMetaServe(t *testing.T, respHeaders map[string]string, status int, body string) *metaServe {
	t.Helper()
	ms := &metaServe{Req: make(chan *http.Request, 8)}
	ms.Srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ms.Req <- r
		for k, v := range respHeaders {
			w.Header().Set(k, v)
		}
		if status == 0 {
			status = http.StatusOK
		}
		if body == "" {
			body = `{"data":{"mailbox_position":0,"dialog_position":0,"messages":[]}}`
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ms.Srv.Close)
	return ms
}

// wantNoIdentityHeaders 断言请求零身份四头（态2 凭据头 only/防污染锚）。
func wantNoIdentityHeaders(t *testing.T, r *http.Request) {
	t.Helper()
	for _, k := range []string{
		types.HeaderAiteamProject, types.HeaderAiteamColumn,
		types.HeaderAiteamSession, types.HeaderAiteamRole,
	} {
		if got := r.Header.Get(k); got != "" {
			t.Errorf("%s = %q, want 空（该态不得携带身份头）", k, got)
		}
	}
}

// TestMCPMetaBindingHit 态2 绑定解析两跳：hop1=凭据头 only（零身份四头——身份
// 判定权全归 serve 绑定表）取回显身份；hop2=解析身份纯显式发业务请求（零凭据
// 头=零绑定写入零竞态）；回显尾行 (bound)。
func TestMCPMetaBindingHit(t *testing.T) {
	ms := newMetaServe(t, map[string]string{
		types.HeaderAiteamIdentity:       "p-a/05/bound-sess/executor",
		types.HeaderAiteamIdentitySource: "bound",
	}, 0, "")
	deps := newToolDeps(t, ms.Srv.URL) // 启动默认身份在（≠绑定身份——sender 记绑定真身的前置）

	m := callToolMeta(t, deps, "aiteam_status", "",
		fmt.Sprintf(`{"session_id":%q,"runtime_scope":"main"}`, validMetaHostID))
	text := wantToolResult(t, m, false)

	// hop1：凭据头 only。
	r1 := <-ms.Req
	wantHeader(t, r1, types.HeaderAiteamHostSession, validMetaHostID)
	wantNoIdentityHeaders(t, r1) // 核心锚：零身份头（不把默认身份带给 serve——防声明态误绑定）
	// hop2：解析身份纯显式（业务请求形态）。
	r2 := <-ms.Req
	if got := r2.Header.Get(types.HeaderAiteamHostSession); got != "" {
		t.Errorf("hop2 竟带凭据头 %q，期望零凭据头（纯显式零绑定写入）", got)
	}
	wantHeader(t, r2, types.HeaderAiteamProject, "p-a")
	wantHeader(t, r2, types.HeaderAiteamSession, "bound-sess")
	if !strings.Contains(text, "identity=p-a/05/bound-sess/executor (bound)") {
		t.Errorf("回显尾行缺 bound 形态: %q", text)
	}
}

// TestMCPExplicitArgsWithMeta 态1 显式：args 四参全显式+_meta→请求带身份头=显式值
// +凭据头=hostID（serve 声明绑定生效面）→回显 declared。
func TestMCPExplicitArgsWithMeta(t *testing.T) {
	ms := newMetaServe(t, map[string]string{
		types.HeaderAiteamIdentity:       "p-x/06/exp-sess/controller",
		types.HeaderAiteamIdentitySource: "declared",
	}, 0, "")
	deps := newToolDeps(t, ms.Srv.URL)

	m := callToolMeta(t, deps, "aiteam_status",
		`{"project":"p-x","column":"06","session":"exp-sess","role":"controller"}`,
		fmt.Sprintf(`{"session_id":%q,"runtime_scope":"main"}`, validMetaHostID))
	text := wantToolResult(t, m, false)

	r := <-ms.Req
	wantHeader(t, r, types.HeaderAiteamHostSession, validMetaHostID)
	wantHeader(t, r, types.HeaderAiteamProject, "p-x")
	wantHeader(t, r, types.HeaderAiteamSession, "exp-sess")
	if !strings.Contains(text, "identity=p-x/06/exp-sess/controller (declared)") {
		t.Errorf("回显尾行缺 declared 形态: %q", text)
	}
}

// TestMCPFallbackDefaultNoMeta 态3 启动默认回落：零 args+零 _meta→请求带身份头=
// 默认+**零凭据头**（回落请求不携带凭据头、不触发绑定写入——防单份默认身份污染
// 绑定表）+serve 无回显头→自标 declared。
func TestMCPFallbackDefaultNoMeta(t *testing.T) {
	ms := newMetaServe(t, nil, 0, "") // 无回显头
	deps := newToolDeps(t, ms.Srv.URL)

	m := callToolMeta(t, deps, "aiteam_status", "", "")
	text := wantToolResult(t, m, false)

	r := <-ms.Req
	wantHeader(t, r, types.HeaderAiteamProject, "proj-a")
	wantHeader(t, r, types.HeaderAiteamSession, "sess")
	if got := r.Header.Get(types.HeaderAiteamHostSession); got != "" {
		t.Errorf("回落请求竟带凭据头 %q，期望零凭据头（不触发绑定写入）", got)
	}
	if !strings.Contains(text, "identity=proj-a/05/sess/executor (declared)") {
		t.Errorf("回落态回显尾行缺 declared: %q", text)
	}
}

// TestMCPHardErrorNoIdentity 态4 硬错：零 args+零 _meta+无启动默认→本地 -32602
// （不发网络请求——假 serve 零请求）。
func TestMCPHardErrorNoIdentity(t *testing.T) {
	ms := newMetaServe(t, nil, 0, "")
	deps := newToolDeps(t, ms.Srv.URL)
	deps.Identity = client.Identity{} // 裸形态：无启动默认
	deps.Client.Identity = client.Identity{}

	m := callToolMeta(t, deps, "aiteam_status", "", "")
	wantInvalidParams(t, m)
	select {
	case r := <-ms.Req:
		t.Fatalf("硬错态竟发请求 %v（零网络）", r.URL)
	default:
	}
}

// TestMCPPartialArgsMergeNoCredential 部分显式+默认齐全→逐参合并（现状兼容）+
// **不带凭据头**（合并身份掺默认——绑定写入防污染同口径）。
func TestMCPPartialArgsMergeNoCredential(t *testing.T) {
	ms := newMetaServe(t, map[string]string{
		types.HeaderAiteamIdentity:       "proj-a/06/sess/executor",
		types.HeaderAiteamIdentitySource: "declared",
	}, 0, "")
	deps := newToolDeps(t, ms.Srv.URL)

	m := callToolMeta(t, deps, "aiteam_status", `{"column":"06"}`,
		fmt.Sprintf(`{"session_id":%q,"runtime_scope":"main"}`, validMetaHostID))
	text := wantToolResult(t, m, false)

	r := <-ms.Req
	wantHeader(t, r, types.HeaderAiteamColumn, "06")      // 显式覆盖
	wantHeader(t, r, types.HeaderAiteamProject, "proj-a") // 默认补齐
	if got := r.Header.Get(types.HeaderAiteamHostSession); got != "" {
		t.Errorf("合并态竟带凭据头 %q，期望零凭据头（掺默认身份不触发绑定写入）", got)
	}
	if !strings.Contains(text, "identity=proj-a/06/sess/executor (declared)") {
		t.Errorf("合并态回显尾行缺 declared: %q", text)
	}
}

// TestMCPPartialArgsNoDefaultHardError 部分显式+无启动默认→-32602（无法补齐）。
func TestMCPPartialArgsNoDefaultHardError(t *testing.T) {
	ms := newMetaServe(t, nil, 0, "")
	deps := newToolDeps(t, ms.Srv.URL)
	deps.Identity = client.Identity{}
	deps.Client.Identity = client.Identity{}

	m := callToolMeta(t, deps, "aiteam_status", `{"column":"06"}`, "")
	wantInvalidParams(t, m)
}

// TestMCPSubagentMetaCredential 子代理 id _meta：照带凭据头（「仅请求级解析尝试，
// 拒绝落表」——serve 端 404 教学句 T2 已测；MCP 层职责=原样透传窗凭据）。
func TestMCPSubagentMetaCredential(t *testing.T) {
	ms := newMetaServe(t, nil, http.StatusNotFound,
		`{"error":{"code":"binding_not_found","message":"窗凭据形态不合法（子代理会话 id）——请显式传身份四参"}}`)
	deps := newToolDeps(t, ms.Srv.URL)

	m := callToolMeta(t, deps, "aiteam_status", "",
		fmt.Sprintf(`{"session_id":%q,"runtime_scope":"subagent"}`, subagentMetaHostID))
	text := wantToolResult(t, m, true) // serve 404 透传=isError:true

	r := <-ms.Req
	wantHeader(t, r, types.HeaderAiteamHostSession, subagentMetaHostID)
	if !strings.Contains(text, "binding_not_found") {
		t.Errorf("绑定不中透传缺 binding_not_found 码: %q", text)
	}
}

// TestMCPMetaBindingMissNoFallback 绑定不中（_meta 在+表无行）→serve 404 透传
// **不回落默认身份**（「换了个默认」禁，审查 P2-4）——反证锚：请求零身份头+
// 凭据头在（若回落则请求形态=身份头+零凭据头）。
func TestMCPMetaBindingMissNoFallback(t *testing.T) {
	ms := newMetaServe(t, nil, http.StatusNotFound,
		`{"error":{"code":"binding_not_found","message":"窗凭据尚无身份绑定——首次调用请显式带身份四参"}}`)
	deps := newToolDeps(t, ms.Srv.URL)

	m := callToolMeta(t, deps, "aiteam_status", "",
		fmt.Sprintf(`{"session_id":%q,"runtime_scope":"main"}`, validMetaHostID))
	text := wantToolResult(t, m, true)

	r := <-ms.Req
	wantHeader(t, r, types.HeaderAiteamHostSession, validMetaHostID)
	wantNoIdentityHeaders(t, r) // 未回落：零身份头（回落则默认身份四头在）
	if !strings.Contains(text, "binding_not_found") {
		t.Errorf("绑定不中透传缺码: %q", text)
	}
}

// TestPanelToolsDegradedWithoutIdentity 面板三工具无启动身份降级（T3）：
// deps 零身份→面板工具调用=本地 -32602 教学句（面板观测恒启动身份——裸形态
// mcp 无启动默认，面板面降级四工具不受扰）。
func TestPanelToolsDegradedWithoutIdentity(t *testing.T) {
	ms := newMetaServe(t, nil, 0, "")
	deps := newToolDeps(t, ms.Srv.URL)
	deps.Identity = client.Identity{}
	deps.Client.Identity = client.Identity{}

	// M-60 Phase B T2：board/mailbox=态4 -32602（自解析链双缺硬错）；events=
	// 本地直读零身份可用（缺事件源=isError 非协议错——降级语义自洽）。
	for _, name := range []string{"aiteam_panel_board", "aiteam_panel_mailbox"} {
		m := callTool(t, deps, name, "{}")
		wantInvalidParams(t, m)
	}
	me := callTool(t, deps, "aiteam_panel_events", "{}")
	text := wantToolResult(t, me, true)
	if !strings.Contains(text, "事件源未定位") {
		t.Errorf("events 零身份降级 = %q，期望事件源未定位 isError", text)
	}
}

// TestPanelToolsBoundResolveWithMeta T2 面板通道接入（Phase B——manifest 退役前
// 置）：零启动身份+_meta→面板三工具自解析链（board=handleStatus 态2 两跳；mailbox
// =resolveCallIdentity 态2；events=本地直读零身份）——降级教学句包装撤除后板上态
// /信箱统计在裸形态下经绑定解析可用（面板数据链不断）。
func TestPanelToolsBoundResolveWithMeta(t *testing.T) {
	ms := newMetaServe(t, map[string]string{
		types.HeaderAiteamIdentity:       "p-a/05/bound-s/executor",
		types.HeaderAiteamIdentitySource: "bound",
	}, 0, "")
	deps := newToolDeps(t, ms.Srv.URL)
	deps.Identity = client.Identity{}
	deps.Client.Identity = client.Identity{}

	// board：两跳解析态（hop1+hop2 status）。
	m := callToolMeta(t, deps, "aiteam_panel_board", "",
		fmt.Sprintf(`{"session_id":%q,"runtime_scope":"main"}`, validMetaHostID))
	text := wantToolResult(t, m, false)
	// 假 serve 万用 body 原样透传（handleStatus RawMessage 面）=解析链通锚。
	if !strings.Contains(text, `"mailbox_position":0`) {
		t.Errorf("board 绑定解析透传缺响应体: %q", text)
	}
	r1 := <-ms.Req // hop1 凭据头 only
	if r1.Header.Get(types.HeaderAiteamHostSession) != validMetaHostID {
		t.Errorf("board hop1 凭据头 = %q", r1.Header.Get(types.HeaderAiteamHostSession))
	}
	r2 := <-ms.Req // hop2 纯显式
	if r2.Header.Get(types.HeaderAiteamHostSession) != "" {
		t.Errorf("board hop2 竟带凭据头")
	}
	if r2.Header.Get(types.HeaderAiteamSession) != "bound-s" {
		t.Errorf("board hop2 身份头 = %q，期望绑定真身", r2.Header.Get(types.HeaderAiteamSession))
	}

	// mailbox：同款两跳（结构化统计面）。
	m2 := callToolMeta(t, deps, "aiteam_panel_mailbox", "",
		fmt.Sprintf(`{"session_id":%q,"runtime_scope":"main"}`, validMetaHostID))
	text2 := wantToolResult(t, m2, false)
	if !strings.Contains(text2, `"mailbox_position":0`) {
		t.Errorf("mailbox 绑定解析结果缺统计 JSON 面: %q", text2)
	}
	<-ms.Req       // hop1
	r4 := <-ms.Req // hop2
	if r4.Header.Get(types.HeaderAiteamSession) != "bound-s" {
		t.Errorf("mailbox hop2 身份头 = %q，期望绑定真身", r4.Header.Get(types.HeaderAiteamSession))
	}
}
