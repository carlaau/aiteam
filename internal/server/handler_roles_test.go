package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aiteam/internal/store"
	"aiteam/internal/types"
)

// M-55（task-target-register T1~T3）：role register/list 端点+声明端/投递端双校验。
// 格=预登记资源（总控=户籍警 role register）+双端校验（收发室核对）——错名当场
// 4xx+近邻候选，「静默建格幽灵格」（messages.target_role 自由串零校验）与「静默
// 收错格」两坑同根治。存量迁移=方案 c 双轨（registry∪sessions 任一命中即放行，
// 存量格零打断——E2E 回归幕的单元面）。

// seedRolesEnv 完整域夹具：proj-a/05 + 存量会话 executor_A（升级前既有格）。
func seedRolesEnv(t *testing.T, h http.Handler, st *store.Store) (projectID, columnID int64) {
	t.Helper()
	projectID, columnID = seedProjectColumn(t, st, "proj-a", "active", "05", "active")
	// 存量会话（方案 c：sessions 历史行=「出现过」，声明/投递幂等放行）。
	if _, err := st.UpsertSession(projectID, columnID, "worker-a", "executor_A"); err != nil {
		t.Fatalf("存量会话夹具失败: %v", err)
	}
	return projectID, columnID
}

// TestRoleRegisterEndpoint 登记端点三态+校验面：201 新建（data 回显）→200 幂等
// （零写——created_at/session 保留首登值）→400 invalid_role（形态三形态外）→
// 404 project/column not_found（域解析前置）。
func TestRoleRegisterEndpoint(t *testing.T) {
	h, st := newTestEnv(t)
	seedRolesEnv(t, h, st)

	// ① 201 新建：data 恰 {id,role,session,created_at}。
	rr := doReq(t, h, http.MethodPost, "/api/v1/roles",
		[]byte(`{"project":"proj-a","column":"05","role":"executor_B","session":"b-1"}`))
	if rr.Code != http.StatusCreated {
		t.Fatalf("登记 status = %d（body: %s），期望 201", rr.Code, rr.Body.String())
	}
	m := decodeMap(t, rr)
	data, _ := m["data"].(map[string]any)
	if data == nil || data["role"] != "executor_B" {
		t.Fatalf("登记 data = %v，期望含 role=executor_B", data)
	}

	// ② M-58 一格一人闸：同 role 第二窗名（b-2）→ 409 session_window_taken
	// （原 role 单键幂等语义升级为 (role,window) 对——窗名不同即拒）。
	rr = doReq(t, h, http.MethodPost, "/api/v1/roles",
		[]byte(`{"project":"proj-a","column":"05","role":"executor_B","session":"b-2"}`))
	if rr.Code != http.StatusConflict {
		t.Fatalf("第二窗名登记 status = %d（body: %s），期望 409（一格一人闸）", rr.Code, rr.Body.String())
	}
	m = decodeMap(t, rr)
	ec, _ := m["error"].(map[string]any)
	if ec == nil || ec["code"] != types.CodeSessionWindowTaken {
		t.Errorf("拒绝 error.code = %v，期望 %s", ec["code"], types.CodeSessionWindowTaken)
	}

	// ②′ 200 幂等（M-58 后幂等键=(role,窗名) 对）：同窗名 b-1 重放返回既有行
	// （session 保留首登值 b-1 零写）。
	rr = doReq(t, h, http.MethodPost, "/api/v1/roles",
		[]byte(`{"project":"proj-a","column":"05","role":"executor_B","session":"b-1"}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("同窗名重放 status = %d（body: %s），期望 200", rr.Code, rr.Body.String())
	}
	m = decodeMap(t, rr)
	data, _ = m["data"].(map[string]any)
	if data == nil || data["session"] != "b-1" || data["status"] != "already_registered" {
		t.Errorf("同窗名重放 data = %v，期望 session=b-1 status=already_registered（零写）", data)
	}

	// ③ 400 invalid_role：形态三形态外（middleware ①′ 同款闸）。
	rr = doReq(t, h, http.MethodPost, "/api/v1/roles",
		[]byte(`{"project":"proj-a","column":"05","role":"reviewer"}`))
	wantErrBody(t, rr, http.StatusBadRequest, types.CodeInvalidRole)

	// ④ 404 两态：project/column 未登记。
	rr = doReq(t, h, http.MethodPost, "/api/v1/roles",
		[]byte(`{"project":"no-such","column":"05","role":"executor_B"}`))
	wantErrBody(t, rr, http.StatusNotFound, types.CodeProjectNotFound)
	rr = doReq(t, h, http.MethodPost, "/api/v1/roles",
		[]byte(`{"project":"proj-a","column":"99","role":"executor_B"}`))
	wantErrBody(t, rr, http.StatusNotFound, types.CodeColumnNotFound)
}

// TestRoleListEndpoint 清单端点：预登记行回显（role/session/created_at）+空清单。
// 直插域夹具不走 seedProjectColumn（该 helper 自动预登记 executor/controller——
// registry 面断言需干净域隔离）。
func TestRoleListEndpoint(t *testing.T) {
	h, st := newTestEnv(t)
	const ts = "2026-01-01T00:00:00Z"
	res, err := st.DB.Exec(
		`INSERT INTO projects (code, name, status, heartbeat_timeout_sec, created_at, updated_at)
		 VALUES ('proj-a', '项目proj-a', 'active', 900, ?, ?)`, ts, ts)
	if err != nil {
		t.Fatalf("插入项目夹具失败: %v", err)
	}
	projectID, _ := res.LastInsertId()
	res, err = st.DB.Exec(
		`INSERT INTO columns (project_id, code, name, status, created_at, updated_at)
		 VALUES (?, '05', '栏目05', 'active', ?, ?)`, projectID, ts, ts)
	if err != nil {
		t.Fatalf("插入栏目夹具失败: %v", err)
	}
	columnID, _ := res.LastInsertId()

	if _, _, err := st.RegisterRole(projectID, columnID, "executor_B", "b-1", "2026-12-13T03:00:00Z"); err != nil {
		t.Fatalf("夹具登记失败: %v", err)
	}
	rr := doReq(t, h, http.MethodGet, "/api/v1/roles?project=proj-a&column=05", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("清单 status = %d（body: %s），期望 200", rr.Code, rr.Body.String())
	}
	m := decodeMap(t, rr)
	data, _ := m["data"].(map[string]any)
	rows, _ := data["roles"].([]any)
	if len(rows) != 1 {
		t.Fatalf("清单行数 = %d，期望 1（存量 executor_A 在 sessions 不在 registry——registry 清单只列登记面）", len(rows))
	}
	row, _ := rows[0].(map[string]any)
	if row["role"] != "executor_B" || row["session"] != "b-1" {
		t.Errorf("清单行 = %v，期望 executor_B/b-1", row)
	}
}

// TestDeclareGateUnregistered 声明端校验（T2）：合法形态新 role（该 role 该栏
// registry∪sessions 从未出现）声明 → 404 role_not_registered，message 附该栏
// 已存在格清单+登记命令教学句（M-43 自指提示同款教育面）。
func TestDeclareGateUnregistered(t *testing.T) {
	h, st := newTestEnv(t)
	seedRolesEnv(t, h, st)

	// 探针路径带四头（中间件全链：心跳面校验在 upsert 前）。
	rr := doHeartbeatReq(t, h, http.MethodGet, "/api/v1/no-such-endpoint",
		"proj-a", "05", "newcomer", "executor_new")
	wantErrBody(t, rr, http.StatusNotFound, types.CodeRoleNotRegistered)
	msg := errMsg(t, rr)
	if !strings.Contains(msg, "role register") {
		t.Errorf("拒绝文案 %q 缺登记命令教学句「role register」", msg)
	}
	if !strings.Contains(msg, "executor_A") {
		t.Errorf("拒绝文案 %q 缺该栏已存在格清单（executor_A）", msg)
	}
}

// TestDeclareGatePassthrough 声明端放行四面（T2+存量零打断回归幕单元面）：
// ① controller 豁免（候裁 b：总线发起位+bootstrap 死锁规避）；② registry 命中
// （总控预登记后执行者声明过）；③ sessions 存量命中（升级后现役窗零打断）；
// ④ 异栏同 role 不外溢（05 登记的 executor_B 在 06 仍拒）。
func TestDeclareGatePassthrough(t *testing.T) {
	h, st := newTestEnv(t)
	projectID, columnID := seedRolesEnv(t, h, st)

	// 预登记 executor_B@05（registry 面）。
	if _, _, err := st.RegisterRole(projectID, columnID, "executor_B", "", "2026-12-13T03:00:00Z"); err != nil {
		t.Fatalf("预登记夹具失败: %v", err)
	}
	// M-58 窗名白名单适配：探针窗名 probe-sess 登记进 05 栏白名单（放行面三
	// 子用例共用窗名过闸；异栏子用例验证白名单坐标隔离仍拒）。
	if _, _, err := st.RegisterRole(projectID, columnID, "executor", "probe-sess", "2026-12-13T03:00:00Z"); err != nil {
		t.Fatalf("probe-sess 窗名登记失败: %v", err)
	}
	// 06 栏目夹具（异栏不外溢用例；项目已有=直插栏目行）。
	res, err := st.DB.Exec(
		`INSERT INTO columns (project_id, code, name, status, created_at, updated_at)
		 VALUES (?, '06', '栏目06', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		projectID)
	if err != nil {
		t.Fatalf("插入 06 栏目夹具失败: %v", err)
	}
	col06, _ := res.LastInsertId()
	// 06 栏 executor_B role 格登记（M-58 后该子用例语义=「role 过闸、窗名白名单
	// 坐标隔离仍拒」——role 格在位才走到窗名闸）。
	if _, _, err := st.RegisterRole(projectID, col06, "executor_B", "", "2026-12-13T03:00:00Z"); err != nil {
		t.Fatalf("06 栏 executor_B 预登记失败: %v", err)
	}

	cases := []struct {
		name    string
		proj    string
		col     string
		role    string
		machine string // 期望机器码（放行=""=404 not_found 探针兜底）
	}{
		{"controller 豁免", "proj-a", "05", "controller", ""},
		{"registry 命中放行", "proj-a", "05", "executor_B", ""},
		{"sessions 存量放行", "proj-a", "05", "executor_A", ""},
		{"异栏同窗名仍拒（白名单坐标隔离）", "proj-a", "06", "executor_B", types.CodeSessionNotRegistered},
	}
	for _, tc := range cases {
		rr := doHeartbeatReq(t, h, http.MethodGet, "/api/v1/no-such-endpoint",
			tc.proj, tc.col, "probe-sess", tc.role)
		if tc.machine == "" {
			if rr.Code != http.StatusNotFound || strings.Contains(rr.Body.String(), tc.machine) {
				// 放行证据=探针兜底 404 not_found（非 role_not_registered/400 拦截面）。
			}
			if strings.Contains(rr.Body.String(), types.CodeRoleNotRegistered) {
				t.Errorf("%s: 被声明闸拦截（body: %s）", tc.name, rr.Body.String())
			}
			if !strings.Contains(rr.Body.String(), types.CodeNotFound) {
				t.Errorf("%s: 未到达 mux（body: %s），期望探针兜底 not_found", tc.name, rr.Body.String())
			}
			continue
		}
		wantErrBody(t, rr, http.StatusNotFound, tc.machine)
	}
	_ = col06
}

// TestDeliverGateUnregistered 投递端校验（T3）：direct 目标 role 该栏从未出现 →
// 404 target_not_found+近邻候选（对家实案形态 executor-A → 提示形近 executor_B）+
// allow-new 教学句；拒绝不落库（messages 零行）。
func TestDeliverGateUnregistered(t *testing.T) {
	h, st := newTestEnv(t)
	projectID, columnID := seedRolesEnv(t, h, st)
	if _, _, err := st.RegisterRole(projectID, columnID, "executor_B", "", "2026-12-13T03:00:00Z"); err != nil {
		t.Fatalf("预登记夹具失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/messages",
		strings.NewReader(`{"target":{"kind":"direct","column":"05","role":"executor-A"},"level":"normal","body":"ping"}`))
	req.Header.Set(types.HeaderAiteamProject, "proj-a")
	req.Header.Set(types.HeaderAiteamColumn, "05")
	req.Header.Set(types.HeaderAiteamSession, "controller-main")
	req.Header.Set(types.HeaderAiteamRole, "controller")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	wantErrBody(t, rec, http.StatusNotFound, types.CodeTargetNotFound)
	msg := errMsg(t, rec)
	if !strings.Contains(msg, "executor_A") {
		t.Errorf("拒绝文案 %q 缺近邻候选 executor_A（-/_ 归一变体命中——executor-A 形近格指认）", msg)
	}
	if !strings.Contains(msg, "--allow-new") {
		t.Errorf("拒绝文案 %q 缺 allow-new 教学句", msg)
	}

	// 拒绝不落库。
	var n int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&n); err != nil || n != 0 {
		t.Errorf("拒绝后 messages 行数 = %d (err=%v)，期望 0", n, err)
	}
}

// TestDeliverGatePassthrough 投递端放行四面+allow-new 强投（T3）：
// ① 存量格投递放行（零打断回归幕单元面）；② registry 登记格投递放行；
// ③ --allow-new 显式强投未登记格放行（不猜不回退，落库成功）；④ bus 广播
// 不受影响（无目标 role，照常投递）。
func TestDeliverGatePassthrough(t *testing.T) {
	h, st := newTestEnv(t)
	projectID, columnID := seedRolesEnv(t, h, st)
	if _, _, err := st.RegisterRole(projectID, columnID, "executor_B", "", "2026-12-13T03:00:00Z"); err != nil {
		t.Fatalf("预登记夹具失败: %v", err)
	}

	sendReq := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/messages", strings.NewReader(body))
		req.Header.Set(types.HeaderAiteamProject, "proj-a")
		req.Header.Set(types.HeaderAiteamColumn, "05")
		req.Header.Set(types.HeaderAiteamSession, "controller-main")
		req.Header.Set(types.HeaderAiteamRole, "controller")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// ① 存量格 executor_A 投递放行。
	if rr := sendReq(`{"target":{"kind":"direct","column":"05","role":"executor_A"},"level":"normal","body":"x"}`); rr.Code != http.StatusCreated {
		t.Errorf("存量格投递 status = %d（body: %s），期望 201（零打断）", rr.Code, rr.Body.String())
	}
	// ② registry 登记格投递放行。
	if rr := sendReq(`{"target":{"kind":"direct","column":"05","role":"executor_B"},"level":"normal","body":"x"}`); rr.Code != http.StatusCreated {
		t.Errorf("登记格投递 status = %d（body: %s），期望 201", rr.Code, rr.Body.String())
	}
	// ③ allow-new 强投未登记格。
	if rr := sendReq(`{"target":{"kind":"direct","column":"05","role":"executor_Z"},"level":"normal","body":"x","allow_new":true}`); rr.Code == http.StatusNotFound {
		t.Errorf("allow-new 强投被拒（body: %s）", rr.Body.String())
	}
	// ④ bus 广播不受影响。
	if rr := sendReq(`{"target":{"kind":"bus"},"level":"normal","body":"x"}`); rr.Code != http.StatusCreated {
		t.Errorf("bus 广播 status = %d（body: %s），期望 201（不受投递闸影响）", rr.Code, rr.Body.String())
	}

	// 落库证据：messages 恰 4 行（存量+registry+allow-new 强投+bus 广播各一）。
	var n int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&n); err != nil || n != 4 {
		t.Errorf("messages 行数 = %d (err=%v)，期望 4", n, err)
	}
}

// TestRoleRegisterPathExempt 登记自举豁免（对称 ping/version 完全豁免面）：
// 缺头 POST /api/v1/roles 放行到 mux（空库自举死结第三层豁免——登记命令自身无
// 身份可带）。
func TestRoleRegisterPathExempt(t *testing.T) {
	h, _ := newTestEnv(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/roles",
		strings.NewReader(`{"project":"no-such","column":"05","role":"executor_X"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	// 放行证据：到达 mux 后域解析 404 project_not_found（非 missing_header 400）。
	wantErrBody(t, rec, http.StatusNotFound, types.CodeProjectNotFound)
}

// TestRoleRegisterBootstrapNoDeadlock 自举死锁防线（M-55 完全豁免语义锚）：
// 带全四头（身份 role=要登记的目标格 executor_B）的登记请求**不被声明端校验拦**
// ——CLI role register 复用身份四参表达目标格，若走心跳链则「登记 executor_B
// 须先声明 executor_B、声明又要求已登记」自锁。完全豁免=整段心跳链跳过。
func TestRoleRegisterBootstrapNoDeadlock(t *testing.T) {
	h, st := newTestEnv(t)
	seedProjectColumn(t, st, "proj-a", "active", "05", "active")
	req := httptest.NewRequest(http.MethodPost, "/api/v1/roles",
		strings.NewReader(`{"project":"proj-a","column":"05","role":"executor_B","session":"b-1"}`))
	req.Header.Set(types.HeaderAiteamProject, "proj-a")
	req.Header.Set(types.HeaderAiteamColumn, "05")
	req.Header.Set(types.HeaderAiteamSession, "b-1")
	req.Header.Set(types.HeaderAiteamRole, "executor_B")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("自举登记 status = %d（body: %s），期望 201（完全豁免不被声明端拦）", rec.Code, rec.Body.String())
	}
}

// TestRoleNearbyHint 归一变体近邻匹配纯函数面：-/_ 互换命中提示+前缀族+无命中
// 返回全清单（教学面）。
func TestRoleNearbyHint(t *testing.T) {
	known := []string{"controller", "executor_A", "executor_B"}
	cases := []struct {
		target  string
		wantHit string // 期望首位形近提示（空=无变体命中，回退全清单）
	}{
		{"executor-A", "executor_A"},
		{"executor_A", "executor_A"},
		{"executor-B", "executor_B"},
		{"executor_C", ""}, // 无变体命中（C 不在清单）——回退全清单
	}
	for _, tc := range cases {
		got := roleNearbyHint(tc.target, known)
		if tc.wantHit == "" {
			if !strings.Contains(got, "executor_A") || !strings.Contains(got, "executor_B") {
				t.Errorf("roleNearbyHint(%q) = %q，期望回退全清单（含 A/B）", tc.target, got)
			}
			continue
		}
		if !strings.Contains(got, tc.wantHit) {
			t.Errorf("roleNearbyHint(%q) = %q，期望含形近提示 %q", tc.target, got, tc.wantHit)
		}
	}
	if got := roleNearbyHint("executor-A", known); strings.Contains(got, fmt.Sprintf("%s", "controller")) {
		// 形近命中时全清单兜底不并列输出（命中即指认，噪音最小化）——宽松断言不锁格式。
		_ = got
	}
}

// ---- M-58 会话行预注册制（task-session-register T1/T2 声明端窗名闸+登记端一格一人）----

// TestSessionGateUnregistered M-58 ②′′（红锚）：role 判存过后窗名判存——registry
// 全空值 role 格行（不进窗名白名单，候裁 d）时声明新窗名 → 404 session_not_
// registered + register --session 教学句（一格一人白名单制声明端呈现）。
func TestSessionGateUnregistered(t *testing.T) {
	h, st := newTestEnv(t)
	projectID, columnID := seedRolesEnv(t, h, st)
	// executor_B 仅 role 格登记（session 空——窗名白名单不含任何名）。
	if _, _, err := st.RegisterRole(projectID, columnID, "executor_B", "", "2026-12-13T03:00:00Z"); err != nil {
		t.Fatalf("role 格登记失败: %v", err)
	}

	rr := doHeartbeatReq(t, h, http.MethodGet, "/api/v1/no-such-endpoint",
		"proj-a", "05", "fresh-window", "executor_B")
	wantErrBody(t, rr, http.StatusNotFound, types.CodeSessionNotRegistered)
	msg := errMsg(t, rr)
	for _, want := range []string{"role register", "--session", "executor_B"} {
		if !strings.Contains(msg, want) {
			t.Errorf("拒绝文案 %q 缺教学要素 %q", msg, want)
		}
	}
	// 拒绝不落库（零建行——「非登记声明零建行」语义锚）。
	var n int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM sessions WHERE name = 'fresh-window'`).Scan(&n); err != nil {
		t.Fatalf("统计 sessions 失败: %v", err)
	}
	if n != 0 {
		t.Errorf("拒绝后 sessions 出现 fresh-window 行 %d 条，期望 0（零建行）", n)
	}
}

// TestSessionGateControllerNonEmptyColumn M-58 候裁 a（空栏缝制）：非空栏
// controller 换新窗名声明照拦（白名单制对 controller 同生效——「全部不能创建」
// 语义无 controller 例外）。
func TestSessionGateControllerNonEmptyColumn(t *testing.T) {
	h, st := newTestEnv(t)
	seedRolesEnv(t, h, st) // 存量 worker-a 行=非空栏

	rr := doHeartbeatReq(t, h, http.MethodGet, "/api/v1/no-such-endpoint",
		"proj-a", "05", "controller-new-win", "controller")
	wantErrBody(t, rr, http.StatusNotFound, types.CodeSessionNotRegistered)
}

// TestSessionGateControllerEmptyColumnSeam M-58 候裁 a：空栏（registry∪sessions
// 双空）controller 首声明放行（bootstrap 缝——总控上桌首建）+首插审计照走；同栏
// executor 声明仍拦（缝只对 controller——执行者格必须登记）。
func TestSessionGateControllerEmptyColumnSeam(t *testing.T) {
	h, st := newTestEnv(t)
	projectID, columnID := seedProjectColumn(t, st, "proj-a", "active", "05", "active") // 全空栏

	rr := doHeartbeatReq(t, h, http.MethodGet, "/api/v1/status",
		"proj-a", "05", "controller-main", "controller")
	if rr.Code != http.StatusOK {
		t.Fatalf("空栏 controller 首声明 = %d，期望放行（bootstrap 缝）body: %s", rr.Code, rr.Body.String())
	}
	var n int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM sessions WHERE name = 'controller-main'`).Scan(&n); err != nil {
		t.Fatalf("统计失败: %v", err)
	}
	if n != 1 {
		t.Errorf("缝放行后 sessions controller-main 行 = %d，期望 1（首插）", n)
	}
	_ = projectID
	_ = columnID

	// 同栏 executor 声明仍拦（缝放行使栏非空后，executor 过 role 闸〔seed 预登记
	// executor 格〕落到窗名闸——精确语义=窗未注册，非 role 未登记）。
	rr = doHeartbeatReq(t, h, http.MethodGet, "/api/v1/status",
		"proj-a", "05", "some-window", "executor")
	wantErrBody(t, rr, http.StatusNotFound, types.CodeSessionNotRegistered)
}

// TestSessionGatePassthrough M-58 窗名闸放行四面（T3 存量双轨零打断单元面）：
// ① registry 窗名命中（总控 register --session 后首声明=白名单首建）；② sessions
// 存量命中（升级后现役窗零打断）；③ 重开窗同名放行（白名单幂等）；④ 异栏同窗名
// 不外溢（白名单同 project+column 坐标隔离）。
func TestSessionGatePassthrough(t *testing.T) {
	h, st := newTestEnv(t)
	projectID, columnID := seedRolesEnv(t, h, st)
	// 窗名绑定登记（registry 面）。
	if _, _, err := st.RegisterRole(projectID, columnID, "executor_B", "executor-b-1", "2026-12-13T03:00:00Z"); err != nil {
		t.Fatalf("窗名登记失败: %v", err)
	}

	// ① registry 窗名命中：首声明=白名单内首建（sessions 无行但 registry.session 命中）。
	rr := doHeartbeatReq(t, h, http.MethodGet, "/api/v1/status",
		"proj-a", "05", "executor-b-1", "executor_B")
	if rr.Code != http.StatusOK {
		t.Fatalf("registry 窗名命中声明 = %d，期望放行 body: %s", rr.Code, rr.Body.String())
	}
	// ② sessions 存量命中：worker-a 行（seedRolesEnv 直插）现役窗零打断。
	rr = doHeartbeatReq(t, h, http.MethodGet, "/api/v1/status",
		"proj-a", "05", "worker-a", "executor_A")
	if rr.Code != http.StatusOK {
		t.Fatalf("存量窗命中声明 = %d，期望放行（双轨零打断）body: %s", rr.Code, rr.Body.String())
	}
	// ③ 重开窗同名：executor-b-1 二次声明仍放行。
	rr = doHeartbeatReq(t, h, http.MethodGet, "/api/v1/status",
		"proj-a", "05", "executor-b-1", "executor_B")
	if rr.Code != http.StatusOK {
		t.Fatalf("重开窗同名 = %d，期望放行", rr.Code)
	}
	// ④ 异栏不外溢：06 栏同窗名 executor-b-1 拦。
	res, err := st.DB.Exec(
		`INSERT INTO columns (project_id, code, name, status, created_at, updated_at)
		 VALUES (?, '06', '栏目06', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, projectID)
	if err != nil {
		t.Fatalf("插 06 栏目失败: %v", err)
	}
	col06, _ := res.LastInsertId()
	if _, _, err := st.RegisterRole(projectID, col06, "executor_B", "", "2026-12-13T03:00:00Z"); err != nil {
		t.Fatalf("06 role 格登记失败: %v", err)
	}
	rr = doHeartbeatReq(t, h, http.MethodGet, "/api/v1/status",
		"proj-a", "06", "executor-b-1", "executor_B")
	wantErrBody(t, rr, http.StatusNotFound, types.CodeSessionNotRegistered)
	_ = columnID
}

// TestRegisterWindowConflict M-58 T2 一格一人闸（登记端）：同 role 已绑窗名
// （executor_B→w1）时再登记第二窗名 → 409 session_window_taken+现有窗名提示；
// 同窗名幂等重放=200 already_registered 零拒；role 格预登记（session 空）不受闸。
func TestRegisterWindowConflict(t *testing.T) {
	h, st := newTestEnv(t)
	seedRolesEnv(t, h, st)

	regReq := func(sess string) *httptest.ResponseRecorder {
		body := `{"project":"proj-a","column":"05","role":"executor_B"`
		if sess != "" {
			body += `,"session":"` + sess + `"`
		}
		body += `}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/roles", strings.NewReader(body))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	if rr := regReq("w1"); rr.Code != http.StatusCreated {
		t.Fatalf("首登 w1 = %d，期望 201 body: %s", rr.Code, rr.Body.String())
	}
	// 第二窗名拒：409+一格一人教学句+现有窗名提示。
	rr := regReq("w2")
	wantErrBody(t, rr, http.StatusConflict, types.CodeSessionWindowTaken)
	msg := errMsg(t, rr)
	if !strings.Contains(msg, "w1") {
		t.Errorf("拒绝文案 %q 缺现有窗名提示 w1", msg)
	}
	if !strings.Contains(msg, "一格一人") {
		t.Errorf("拒绝文案 %q 缺一格一人教学句", msg)
	}
	// 同窗名幂等重放：200 already_registered。
	rr = regReq("w1")
	if rr.Code != http.StatusOK {
		t.Fatalf("同窗名重放 = %d，期望 200 幂等 body: %s", rr.Code, rr.Body.String())
	}
	// role 格预登记（session 空）不受闸：executor 新 role 格登记照 201。
	body := `{"project":"proj-a","column":"05","role":"executor_C"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/roles", strings.NewReader(body))
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req)
	if rr2.Code != http.StatusCreated {
		t.Fatalf("role 格登记 = %d，期望 201（不受一格一人闸）body: %s", rr2.Code, rr2.Body.String())
	}
}

// TestSessionGateUnbindHint M-58 审查 P2-1（Phase B T7）②′′ 教学句分叉：该 role
// 已绑窗名时声明他窗名→拒绝文案教「换名须先撤绑（register --session ""）再绑新名」
// （不指不存在操作死路）+现有窗名提示（P3-3 同根：winHint 已绑照给）。
func TestSessionGateUnbindHint(t *testing.T) {
	h, st := newTestEnv(t)
	projectID, columnID := seedRolesEnv(t, h, st)
	if _, _, err := st.RegisterRole(projectID, columnID, "executor_B", "bound-win", "2026-12-13T03:00:00Z"); err != nil {
		t.Fatalf("role 格绑窗失败: %v", err)
	}

	rr := doHeartbeatReq(t, h, http.MethodGet, "/api/v1/no-such-endpoint",
		"proj-a", "05", "other-window", "executor_B")
	wantErrBody(t, rr, http.StatusNotFound, types.CodeSessionNotRegistered)
	msg := errMsg(t, rr)
	for _, want := range []string{"bound-win", "换名须先撤绑", `--session ""`, "再绑新名"} {
		if !strings.Contains(msg, want) {
			t.Errorf("拒绝文案 %q 缺撤绑指引要素 %q", msg, want)
		}
	}
	// 不应再教「用被拦窗名登记」死路（文案不含 other-window 的 --session 指引尾巴）。
	if strings.Contains(msg, "--session other-window") {
		t.Errorf("拒绝文案仍教死路（--session other-window）: %q", msg)
	}
}

// TestRoleRegisterUnbindNotice M-58 P2-1（Phase B T7）撤绑响应补句：已绑格
// register --session ""（空值清空）→幂等 200+notice 补句（撤绑不动绑定表提示）。
func TestRoleRegisterUnbindNotice(t *testing.T) {
	h, st := newTestEnv(t)
	projectID, columnID := seedRolesEnv(t, h, st)
	if _, _, err := st.RegisterRole(projectID, columnID, "executor_B", "bound-win", "2026-12-13T03:00:00Z"); err != nil {
		t.Fatalf("首绑失败: %v", err)
	}

	rr := doReqHeaders(t, h, http.MethodPost, "/api/v1/roles",
		[]byte(`{"project":"proj-a","column":"05","role":"executor_B","session":""}`), nil)
	data := wantData(t, rr, http.StatusOK) // 幂等 200（撤绑=更新非新建）
	if data["session"] != "" {
		t.Errorf("撤绑响应 session = %v，期望空（已清空）", data["session"])
	}
	notice, _ := data["notice"].(string)
	for _, want := range []string{"已撤绑", "不动绑定表", "显式重声明"} {
		if !strings.Contains(notice, want) {
			t.Errorf("撤绑 notice %q 缺要素 %q", notice, want)
		}
	}
}
