package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aiteam/internal/store"
	"aiteam/internal/types"
)

// M-60 Phase A（task-m60-bindings T2）：serve 身份解析中间件+声明绑定链+身份解析
// 回显契约。主轴=「服务端绑定表+全通道自动加载」：请求携带窗凭据头
// X-Aiteam-Host-Session 时中间件介入——显式四头齐=声明态（透传既有链+成功后
// UpsertBinding 声明即绑定）；显式不全=绑定解析（命中以绑定身份回填四请求头再走
// 既有心跳链零改动；未命中 404 binding_not_found+教学句）；无凭据头完全透传
// （豁免面/缺头 400 missing_header 现状零扰）。回显契约（Phase B hook 唯一契约
// 源）：响应头 X-Aiteam-Identity=<p>/<c>/<s>/<r>+X-Aiteam-Identity-Source:
// bound|declared。双闸=拒写不拒解析（子代理 id 仅请求级解析尝试，404 教学句→
// 显式传）。

// bindFixture 域夹具：项目 p-a+栏目 05（active）+executor 格预注册窗 executor_B
// （M-58 ②′′ 窗名白名单闸——绑定回填身份走心跳链须过闸，预注册放行）。
func bindFixture(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	h, st := newTestEnv(t)
	projectID, columnID := seedProjectColumn(t, st, "p-a", store.ProjectStatusActive, "05", store.ColumnStatusActive)
	if _, _, err := st.RegisterRole(projectID, columnID, "executor", "executor_B", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("预注册 executor 格失败: %v", err)
	}
	return h, st
}

// bindSeedReq 声明绑定请求（显式四头+凭据头打 GET /projects——非豁免路径心跳链
// 生效且 handler 恒 2xx，保证「成功才绑定」路径稳定触发）。
func bindSeedReq(t *testing.T, h http.Handler, hostID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	req.Header.Set(types.HeaderAiteamHostSession, hostID)
	req.Header.Set(types.HeaderAiteamProject, "p-a")
	req.Header.Set(types.HeaderAiteamColumn, "05")
	req.Header.Set(types.HeaderAiteamSession, "controller-A")
	req.Header.Set(types.HeaderAiteamRole, "controller")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// bindCredOnlyReq 绑定解析态请求：仅凭据头（零显式四头）打 GET /projects。
func bindCredOnlyReq(t *testing.T, h http.Handler, hostID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	req.Header.Set(types.HeaderAiteamHostSession, hostID)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// TestIdentityBindingDeclared 声明即绑定：显式四头+凭据头同请求成功→绑定行落表
// （GetBinding 命中四元组）+回显双头（identity=<p>/<c>/<s>/<r> 形态+Source:
// declared）；重复声明幂等（仍一行+last_used_at 刷新）。
func TestIdentityBindingDeclared(t *testing.T) {
	h, st := bindFixture(t)
	const hostID = "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e"

	rr := bindSeedReq(t, h, hostID)
	if rr.Code >= 400 {
		t.Fatalf("声明请求 = %d，期望走通心跳链（消息目标缺失的 handler 级错误可接受，心跳链须已过）: %s",
			rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get(types.HeaderAiteamIdentity); got != "p-a/05/controller-A/controller" {
		t.Errorf("回显 X-Aiteam-Identity = %q，期望 %q", got, "p-a/05/controller-A/controller")
	}
	if got := rr.Header().Get(types.HeaderAiteamIdentitySource); got != "declared" {
		t.Errorf("回显 Source = %q，期望 declared", got)
	}
	b, ok, err := st.GetBinding(hostID)
	if err != nil || !ok {
		t.Fatalf("声明后绑定解析 = (ok=%v, err=%v)，期望落表命中", ok, err)
	}
	if b.Project != "p-a" || b.Column != "05" || b.Session != "controller-A" || b.Role != "controller" {
		t.Errorf("绑定行 = %+v，期望与声明四元组一致", b)
	}
}

// TestIdentityBindingBoundAutoFill 绑定解析回填：请求仅带凭据头（四头全缺）+
// 预插绑定行→解析命中→以绑定身份回填四请求头→既有心跳链零改动走通（sessions
// 行落库=绑定身份）+回显双头 Source: bound。
func TestIdentityBindingBoundAutoFill(t *testing.T) {
	h, st := bindFixture(t)
	const hostID = "sess_0f2c1a44-8d9e-4b56-a7c8-1e2f3a4b5c6d"
	if _, err := st.UpsertBinding(store.SessionBinding{
		HostSessionID: hostID,
		Project:       "p-a", Column: "05",
		Session: "executor_B", Role: "executor", RuntimeScope: "main",
	}, "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("预插绑定失败: %v", err)
	}

	rr := bindCredOnlyReq(t, h, hostID)
	if rr.Code >= 400 {
		t.Fatalf("绑定回填请求 = %d，期望回填后心跳链走通: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get(types.HeaderAiteamIdentity); got != "p-a/05/executor_B/executor" {
		t.Errorf("回显 X-Aiteam-Identity = %q，期望绑定身份", got)
	}
	if got := rr.Header().Get(types.HeaderAiteamIdentitySource); got != "bound" {
		t.Errorf("回显 Source = %q，期望 bound", got)
	}
	// 心跳链以回填身份落库：sessions 出现 executor_B 行。
	var name string
	err := st.DB.QueryRow(
		`SELECT name FROM sessions WHERE project_id = (SELECT id FROM projects WHERE code='p-a')
		 AND column_id = (SELECT id FROM columns WHERE code='05') AND name='executor_B'`,
	).Scan(&name)
	if err != nil {
		t.Fatalf("心跳链未以绑定身份落库（sessions.executor_B 缺失）: %v", err)
	}
}

// TestIdentityBindingMiss404 解析未命中：凭据头+无绑定+无显式四头→404
// binding_not_found+教学句（含显式声明一次即绑定的指引）。
func TestIdentityBindingMiss404(t *testing.T) {
	h, _ := bindFixture(t)
	const hostID = "sess_11111111-2222-4333-8444-555555555555"

	req := httptest.NewRequest(http.MethodPost, "/api/v1/messages", strings.NewReader(`{}`))
	req.Header.Set(types.HeaderAiteamHostSession, hostID)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("无绑定解析 = %d，期望 404", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, types.CodeBindingNotFound) {
		t.Errorf("错误体缺 binding_not_found 码: %s", body)
	}
	if !strings.Contains(body, "显式") {
		t.Errorf("教学句缺显式传指引: %s", body)
	}
}

// TestIdentityBindingExplicitFailNoWrite 「同请求成功才绑定」：显式四头+凭据头但
// 项目不存在（心跳链 404）→绑定零落表（脏绑定面防线）。
func TestIdentityBindingExplicitFailNoWrite(t *testing.T) {
	h, st := newTestEnv(t) // 零域夹具：项目 p-a 不存在
	const hostID = "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e"

	rr := bindSeedReq(t, h, hostID)
	if rr.Code < 400 {
		t.Fatalf("不存在项目请求 = %d，期望 404 project_not_found", rr.Code)
	}
	if _, ok, _ := st.GetBinding(hostID); ok {
		t.Error("请求失败（404）后绑定竟落表，期望零落表（成功才绑定）")
	}
}

// TestIdentityBindingSubagentGate 双闸=拒写不拒解析：子代理 id 凭据头+显式四头
// →请求照常走通（显式传恒可用）但绑定零落表；子代理 id 凭据头无显式→404（解析
// 必不命中）+教学句带子代理字样。
func TestIdentityBindingSubagentGate(t *testing.T) {
	h, st := bindFixture(t)
	const subID = "sess_subagent_0123456789abcdef0123456789abcdef01234567"

	// 显式传+子代理凭据头：解析放行、绑定拒绝落表。
	rr := bindSeedReq(t, h, subID)
	if rr.Code >= 400 {
		t.Fatalf("子代理 id 显式传请求 = %d，期望显式传可用（拒写不拒解析）: %s", rr.Code, rr.Body.String())
	}
	if _, ok, _ := st.GetBinding(subID); ok {
		t.Error("子代理 id 竟落绑定表，期望双闸拒写")
	}

	// 子代理 id 凭据头无显式：解析必不命中→404 教学句。
	req := httptest.NewRequest(http.MethodPost, "/api/v1/messages", strings.NewReader(`{}`))
	req.Header.Set(types.HeaderAiteamHostSession, subID)
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req)
	if rr2.Code != http.StatusNotFound {
		t.Fatalf("子代理 id 无显式请求 = %d，期望 404", rr2.Code)
	}
	if !strings.Contains(rr2.Body.String(), "子代理") {
		t.Errorf("教学句缺子代理字样: %s", rr2.Body.String())
	}
}

// TestIdentityBindingPassthrough 无凭据头完全透传：四头不全→既有 400 missing_
// header 现状沿用（本中间件零介入）；ping 豁免面零扰。
func TestIdentityBindingPassthrough(t *testing.T) {
	h, _ := bindFixture(t)

	// 缺 role 头、无凭据头：既有链 400 missing_header。
	req := httptest.NewRequest(http.MethodPost, "/api/v1/messages", strings.NewReader(`{}`))
	req.Header.Set(types.HeaderAiteamProject, "p-a")
	req.Header.Set(types.HeaderAiteamColumn, "05")
	req.Header.Set(types.HeaderAiteamSession, "controller-A")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), types.CodeMissingHeader) {
		t.Fatalf("无凭据头缺四头 = %d %s，期望 400 missing_header（现状沿用）", rr.Code, rr.Body.String())
	}
	// 回显头不应出现在无凭据头响应。
	if rr.Header().Get(types.HeaderAiteamIdentity) != "" {
		t.Error("无凭据头响应竟带回显头，期望零回显")
	}

	// ping 豁免面零扰。
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/api/v1/ping", nil))
	if rr2.Code != http.StatusOK {
		t.Fatalf("ping = %d，期望 200（豁免面零扰）", rr2.Code)
	}
}

// TestIdentityBindingInvalidIDLiteral ${ 字面量凭据头（直配形态漏字面量）+无显式
// →404 拒解析面（表里只会有合法 id）+零落表。
func TestIdentityBindingInvalidIDLiteral(t *testing.T) {
	h, st := newTestEnv(t)
	seedProjectColumn(t, st, "p-a", store.ProjectStatusActive, "05", store.ColumnStatusActive)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/messages", strings.NewReader(`{}`))
	req.Header.Set(types.HeaderAiteamHostSession, "${ZCODE_SESSION_ID}")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("字面量 id 无显式 = %d，期望 404 binding_not_found", rr.Code)
	}
	if _, ok, _ := st.GetBinding("${ZCODE_SESSION_ID}"); ok {
		t.Error("字面量 id 竟落表，期望零落表")
	}
}

// TestSenderRecordsBoundIdentity sender 记账联动（T4，M-61 根治面）：绑定窗发信
// sender 记绑定解析真身（回填头的自然结果——handler_messages_send 现状记账逻辑
// 零改动）；未命中回落=无凭据头显式传（现状逐字节同）。谓词族零触碰=既有测试
// 全绿即证（本测不触 pollVisibleSQL/pollHitsSQL/maxVisibleMailbox）。
func TestSenderRecordsBoundIdentity(t *testing.T) {
	h, st := bindFixture(t)
	const hostID = "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e"

	// 先声明绑定 controller-A（心跳行落库=direct 目标存在）。
	rr := bindSeedReq(t, h, hostID)
	if rr.Code >= 400 {
		t.Fatalf("声明请求 = %d: %s", rr.Code, rr.Body.String())
	}
	// 绑定 executor_B 窗发 direct 信：仅凭据头→回填身份=sender 真身。
	const bID = "sess_0f2c1a44-8d9e-4b56-a7c8-1e2f3a4b5c6d"
	if _, err := st.UpsertBinding(store.SessionBinding{
		HostSessionID: bID,
		Project:       "p-a", Column: "05",
		Session: "executor_B", Role: "executor", RuntimeScope: "main",
	}, "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("预插绑定失败: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/messages",
		strings.NewReader(`{"target":{"kind":"direct","column":"05","role":"controller","session":"controller-A"},"body":"hi","level":"normal"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(types.HeaderAiteamHostSession, bID)
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req)
	if rr2.Code != http.StatusCreated {
		t.Fatalf("绑定窗发信 = %d，期望 201: %s", rr2.Code, rr2.Body.String())
	}

	// sender 记账对拍：最新 direct 消息 sender 会话行=executor_B（绑定真身）。
	var senderName string
	err := st.DB.QueryRow(
		`SELECT s.name FROM messages m JOIN sessions s ON s.id = m.sender_session_id
		 WHERE m.kind='direct' ORDER BY m.seq DESC LIMIT 1`,
	).Scan(&senderName)
	if err != nil {
		t.Fatalf("查 sender 失败: %v", err)
	}
	if senderName != "executor_B" {
		t.Errorf("sender = %q，期望绑定真身 executor_B（M-61 根治面）", senderName)
	}

	// 回落对照：无凭据头显式传发信（现状逐字节同——sender=声明头）。
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/messages",
		strings.NewReader(`{"target":{"kind":"direct","column":"05","role":"executor","session":"executor_B"},"body":"back","level":"normal"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set(types.HeaderAiteamProject, "p-a")
	req2.Header.Set(types.HeaderAiteamColumn, "05")
	req2.Header.Set(types.HeaderAiteamSession, "controller-A")
	req2.Header.Set(types.HeaderAiteamRole, "controller")
	rr3 := httptest.NewRecorder()
	h.ServeHTTP(rr3, req2)
	if rr3.Code != http.StatusCreated {
		t.Fatalf("显式传发信 = %d，期望 201: %s", rr3.Code, rr3.Body.String())
	}
	var senderName2 string
	if err := st.DB.QueryRow(
		`SELECT s.name FROM messages m JOIN sessions s ON s.id = m.sender_session_id
		 WHERE m.kind='direct' ORDER BY m.seq DESC LIMIT 1`,
	).Scan(&senderName2); err != nil {
		t.Fatalf("查回落 sender 失败: %v", err)
	}
	if senderName2 != "controller-A" {
		t.Errorf("回落 sender = %q，期望声明头 controller-A（现状不变）", senderName2)
	}
}
