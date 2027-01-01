package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aiteam/internal/store"
	"aiteam/internal/types"
)

// M-60 Phase A E2E（task-m60-bindings T7，temp 域 CLI/MCP 真链十一幕，红绿对照
// 随单元面先行留痕）：绑定表迁移+声明绑定+env 自动+MCP _meta 自动+sender 真身+
// 回显契约+重绑覆盖/新行并存+子代理双闸+硬错教学句+字面量防护+显式传回归。
// serve=in-process 真装配链（startB8Serve 同款：显式 temp 配置起 serve——db 缺省
// 落 exe 目录勿裸用安装位，更正令红线）；生产 8310 零触碰。

// m60 域常量（与单元面隔离）。
const (
	m60Project = "m60p"
	m60Column  = "c01"
	// 41 位主会话形态（sess_<uuid>——双闸① 形态校验实测锚）。
	m60HostA = "sess_11111111-2222-4333-8444-555555555555" // 幕①声明→幕⑥a 重绑覆盖
	m60HostB = "sess_aaaabbbb-2222-4333-8444-555555555555" // 幕③④ MCP _meta 预绑
	m60HostC = "sess_ccccdddd-2222-4333-8444-555555555555" // 幕⑥b 新 id 声明
	m60SubID = "sess_subagent_0123456789abcdef0123456789abcdef01234567"

	m60CtlWin   = "m60-ctl"
	m60Ctl2Win  = "m60-ctl2"
	m60ExecWin  = "m60-exec"
	m60OtherWin = "m60-other"

	m60TimeLayout = "2006-01-02T15:04:05Z"
)

// startM60Serve in-process serve（显式 temp 配置——更正令红线：db 缺省落 exe 目录
// 勿裸用安装位二进制）。
func startM60Serve(t *testing.T, dbPath string) string {
	t.Helper()
	return startB8Serve(t, dbPath)
}

// seedM60Domain 引导域直插：项目+栏目+双格预登记（M-58 窗名白名单——绑定身份过
// ②′′ 闸须窗名在 registry.session∪sessions.name，role 格带 --session 即预注册窗）。
func seedM60Domain(t *testing.T, dbPath string) {
	t.Helper()
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("seed 打开库失败: %v", err)
	}
	defer func() { _ = st.Close() }()
	const ts = "2026-01-01T00:00:00Z"
	res, err := st.DB.Exec(
		`INSERT INTO projects (code, name, status, heartbeat_timeout_sec, created_at, updated_at)
		 VALUES (?, 'M60 集成测试项目', 'active', 900, ?, ?)`, m60Project, ts, ts)
	if err != nil {
		t.Fatalf("seed 项目失败: %v", err)
	}
	pid, _ := res.LastInsertId()
	res, err = st.DB.Exec(
		`INSERT INTO columns (project_id, code, name, status, created_at, updated_at)
		 VALUES (?, ?, 'M60 集成栏目', 'active', ?, ?)`, pid, m60Column, ts, ts)
	if err != nil {
		t.Fatalf("seed 栏目失败: %v", err)
	}
	cid, _ := res.LastInsertId()
	// M-58 窗名白名单预注册（role 格+窗名一步到位）。
	for _, rc := range []struct{ role, win string }{
		{"controller", m60CtlWin}, {"controller", m60Ctl2Win},
		{"executor", m60ExecWin}, {"executor", m60OtherWin},
	} {
		if _, _, err := st.RegisterRole(pid, cid, rc.role, rc.win, ts); err != nil {
			t.Fatalf("seed 预登记 %s/%s 失败: %v", rc.role, rc.win, err)
		}
	}
}

// m60Send 显式态 send 快捷（四参+--no-mirror，返回退出码；失败时 fatal 带 stderr
// 诊断——退 4 文案定位用）。
func m60Send(t *testing.T, addr string, project, column, session, role string, extra ...string) int {
	t.Helper()
	args := []string{"--project", project, "--column", column, "--session", session,
		"--role", role, "--to-role", "executor", "--body", "m60-e2e", "--no-mirror"}
	args = append(args, extra...)
	var code int
	var stderr string
	_, stderr = captureStdoutStderr(t, func() {
		code = runSend(context.Background(), args, addr)
	})
	if code != 0 {
		t.Fatalf("m60Send(%s@%s) = %d, stderr: %s", session, role, code, stderr)
	}
	return code
}

// TestIntegrationM60SchemaUpgrade 幕〇 存量库升级：user_version=6 库（v0.5.2
// 现役形态）经 serve 装配链重开→迁移 v7 自动补表+user_version=7（P1-2 必测——
// temp 新建库测不出，降版构造存量态）。
func TestIntegrationM60SchemaUpgrade(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "m60-upgrade.db")
	// 第一开至最新，随后人为降回 v6 现役态。v0.6-M63 起 sentinels 表须一并降回
	// v7 形态（additive 列迁移 v8 的 ALTER 不可对已含新列的表重复执行——DROP 后
	// 按 v1 基线重建，迁移链重开时自然补齐身份两列）。
	s1, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("首开失败: %v", err)
	}
	if _, err := s1.DB.Exec(`DROP TABLE session_bindings`); err != nil {
		t.Fatalf("DROP 失败: %v", err)
	}
	if _, err := s1.DB.Exec(`DROP TABLE sentinels`); err != nil {
		t.Fatalf("DROP sentinels 失败: %v", err)
	}
	if _, err := s1.DB.Exec(`CREATE TABLE sentinels (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id   INTEGER NOT NULL REFERENCES sessions(id),
  project_id   INTEGER NOT NULL REFERENCES projects(id),
  column_id    INTEGER NOT NULL REFERENCES columns(id),
  role         TEXT    NOT NULL,
  started_at   TEXT    NOT NULL,
  last_ping_at TEXT    NOT NULL,
  UNIQUE (session_id, column_id, role)
)`); err != nil {
		t.Fatalf("按 v1 基线重建 sentinels 失败: %v", err)
	}
	if _, err := s1.DB.Exec(`PRAGMA user_version=6`); err != nil {
		t.Fatalf("降版失败: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}
	// serve 装配链重开（真迁移面）。
	_ = startM60Serve(t, dbPath)
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("验证开失败: %v", err)
	}
	defer func() { _ = st.Close() }()
	var uv int
	wantUV := store.SchemaVersion()
	if err := st.DB.QueryRow(`PRAGMA user_version`).Scan(&uv); err != nil || uv != wantUV {
		t.Fatalf("user_version = %d (err=%v)，期望 %d（迁移 v7 已应用）", uv, err, wantUV)
	}
	if _, ok, _ := st.GetBinding(m60HostA); ok {
		t.Error("升级后绑定表应空（幂等补表非回填）")
	}
}

// TestIntegrationM60BindingsFullChain 幕①~⑨+⑩：声明绑定→env 自动→重绑覆盖→
// 新行并存→子代理双闸→硬错→字面量防护→显式传回归。
func TestIntegrationM60BindingsFullChain(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "m60-full.db")
	seedM60Domain(t, dbPath)
	addr := startM60Serve(t, dbPath)
	ctx := context.Background()

	// 验证面 store 句柄（serve 与验证共开同一文件库——WAL 多连接安全）。
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("验证句柄打开失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// ── 幕① 显式声明+窗凭据→绑定落表（serve 声明态：显式四头+凭据头同请求
	//    成功→UpsertBinding）。──
	t.Setenv("ZCODE_SESSION_ID", m60HostA)
	if code := m60Send(t, addr, m60Project, m60Column, m60CtlWin, "controller"); code != 0 {
		t.Fatalf("幕① 显式声明 send = %d，期望 0", code)
	}
	b, ok, err := st.GetBinding(m60HostA)
	if err != nil || !ok {
		t.Fatalf("幕① 绑定未落表: ok=%v err=%v", ok, err)
	}
	if b.Session != m60CtlWin || b.Role != "controller" {
		t.Errorf("幕① 绑定行 = %+v，期望声明四元组", b)
	}

	// ── 幕② CLI env 自动调用零四参成功（绑定解析态两跳→OK）。──
	var code int
	var stdout string
	stdout, _ = captureStdoutStderr(t, func() {
		code = runPoll(ctx, nil, addr) // 零四参——env 态
	})
	if code != 0 {
		t.Fatalf("幕② env 自动 poll = %d（stderr 见捕获），期望 0", code)
	}
	if !strings.Contains(stdout, "# pending=") {
		t.Errorf("幕② poll 输出缺摘要行: %q", stdout)
	}

	// ── 幕⑤ 回显双头形态（显式态 declared：http 直发断言 serve 响应头）。──
	{
		req, _ := http.NewRequest(http.MethodGet, addr+"/api/v1/projects", nil)
		req.Header.Set(types.HeaderAiteamHostSession, m60HostA)
		req.Header.Set(types.HeaderAiteamProject, m60Project)
		req.Header.Set(types.HeaderAiteamColumn, m60Column)
		req.Header.Set(types.HeaderAiteamSession, m60CtlWin)
		req.Header.Set(types.HeaderAiteamRole, "controller")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("幕⑤ 请求失败: %v", err)
		}
		resp.Body.Close()
		if got := resp.Header.Get(types.HeaderAiteamIdentity); got != m60Project+"/"+m60Column+"/"+m60CtlWin+"/controller" {
			t.Errorf("幕⑤ X-Aiteam-Identity = %q，期望声明四元组", got)
		}
		if got := resp.Header.Get(types.HeaderAiteamIdentitySource); got != "declared" {
			t.Errorf("幕⑤ Source = %q，期望 declared", got)
		}
	}

	// ── 幕⑥a 同 id 换身份→行覆盖+旧身份不可解析（最近绑定 wins）。重绑目标=
	//    executor 窗（声明端跨 role 重绑合法——M-58 一格一人闸只拦 register 端
	//    同 role 第二窗名，声明端 ②′/②′′ 照窗名白名单判存：纠正场景=AI 发现
	//    回显不对→显式传纠正=重绑自愈，方案 §2.4）。──
	if code := m60Send(t, addr, m60Project, m60Column, m60ExecWin, "executor"); code != 0 {
		t.Fatalf("幕⑥a 重绑 send = %d，期望 0", code)
	}
	b, _, _ = st.GetBinding(m60HostA)
	if b.Session != m60ExecWin || b.Role != "executor" {
		t.Errorf("幕⑥a 重绑行 = %s/%s，期望覆盖为 %s/executor", b.Session, b.Role, m60ExecWin)
	}

	// ── 幕⑥b 新 id 声明→新行+旧行不受影响。──
	t.Setenv("ZCODE_SESSION_ID", m60HostC)
	if code := m60Send(t, addr, m60Project, m60Column, m60ExecWin, "executor"); code != 0 {
		t.Fatalf("幕⑥b 新 id send = %d，期望 0", code)
	}
	bC, okC, _ := st.GetBinding(m60HostC)
	if !okC || bC.Session != m60ExecWin {
		t.Errorf("幕⑥b 新行 = (%+v, %v)，期望 m60-exec 落表", bC, okC)
	}
	bA, _, _ := st.GetBinding(m60HostA)
	if bA.Session != m60ExecWin || bA.Role != "executor" {
		t.Errorf("幕⑥b 旧行被扰 = %+v，期望不受影响（%s/executor）", bA, m60ExecWin)
	}

	// ── 幕⑦ 子代理 id 双闸：env=subagent+显式传→成功（拒写不拒解析）+零落表。──
	t.Setenv("ZCODE_SESSION_ID", m60SubID)
	if code := m60Send(t, addr, m60Project, m60Column, m60CtlWin, "controller"); code != 0 {
		t.Fatalf("幕⑦ 子代理 env+显式传 send = %d，期望 0（显式传恒可用）", code)
	}
	if _, ok, _ := st.GetBinding(m60SubID); ok {
		t.Error("幕⑦ 子代理 id 竟落表，期望双闸拒写")
	}
	// 子代理 env+零显式→本地退 2（形态拒不发请求）。
	stdout, stderr := captureStdoutStderr(t, func() {
		code = runPoll(ctx, nil, addr)
	})
	_ = stdout
	if code != 2 || !strings.Contains(stderr, "子代理") {
		t.Errorf("幕⑦ 子代理 env 零显式 = (%d, %q)，期望退 2+子代理教学句", code, stderr)
	}

	// ── 幕⑧ 无凭据无显式→硬错教学句（本地退 2）。──
	t.Setenv("ZCODE_SESSION_ID", "")
	stdout, stderr = captureStdoutStderr(t, func() {
		code = runSend(ctx, []string{"--to-role", "executor", "--body", "x", "--no-mirror"}, addr)
	})
	if code != 2 || !strings.Contains(stderr, "ZCODE_SESSION_ID") {
		t.Errorf("幕⑧ 双缺 = (%d, %q)，期望退 2+env 教学句", code, stderr)
	}

	// ── 幕⑨ ${ZCODE_SESSION_ID} 字面量防护走 T5 通道（直配形态漏字面量被形态
	//    拒拦，不发请求）。──
	t.Setenv("ZCODE_SESSION_ID", "${ZCODE_SESSION_ID}")
	stdout, stderr = captureStdoutStderr(t, func() {
		code = runPoll(ctx, nil, addr)
	})
	_ = stdout
	if code != 2 || !strings.Contains(stderr, "${") {
		t.Errorf("幕⑨ 字面量 env = (%d, %q)，期望退 2+字面量教学句", code, stderr)
	}

	// ── 幕⑩ 显式传全量回归（env 置空——现状行为：显式态 send 成功+--json 面
	//    逐字节同现状〔resolved_target 键在、零 identity 键〕）。──
	t.Setenv("ZCODE_SESSION_ID", "")
	var jsonOut string
	stdout, _ = captureStdoutStderr(t, func() {
		code = runSend(ctx, []string{"--project", m60Project, "--column", m60Column,
			"--session", m60CtlWin, "--role", "controller",
			"--to-role", "executor", "--body", "m60-regress", "--no-mirror", "--json"}, addr)
	})
	jsonOut = stdout
	if code != 0 {
		t.Fatalf("幕⑩ 显式传回归 send = %d，期望 0", code)
	}
	var jj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(jsonOut)), &jj); err != nil {
		t.Fatalf("幕⑩ --json 非法: %v（%q）", err, jsonOut)
	}
	if _, has := jj["resolved_target"]; !has {
		t.Errorf("幕⑩ --json 缺 resolved_target 键（现状契约）: %v", jj)
	}
	if _, has := jj["identity"]; has {
		t.Errorf("幕⑩ --json 竟含 identity 键（机器面零动红线）: %v", jj)
	}
}

// TestIntegrationM60MCPMetaSender 幕③④：MCP _meta 自动+sender 记绑定真身——
// mcp 以「启动默认身份」（m60-other/executor，≠绑定身份）启动，call_tool aiteam_
// send 零显式+_meta=hostB（预绑 m60-exec）→两跳→send 成功→查库 sender=绑定会话
// m60-exec（≠启动默认——M-61 根治面真链实证）。
func TestIntegrationM60MCPMetaSender(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "m60-mcp.db")
	seedM60Domain(t, dbPath)
	// hostB 预绑 m60-exec（MCP 态2 依赖已建绑定——建立链由幕①形态覆盖，此处
	// store 直插等价态）。
	{
		st, err := store.Open(dbPath)
		if err != nil {
			t.Fatalf("预绑开库失败: %v", err)
		}
		_, err = st.UpsertBinding(store.SessionBinding{
			HostSessionID: m60HostB,
			Project:       m60Project, Column: m60Column,
			Session: m60ExecWin, Role: "executor", RuntimeScope: "main",
		}, time.Now().UTC().Format(m60TimeLayout))
		if err != nil {
			t.Fatalf("预绑失败: %v", err)
		}
		_ = st.Close()
	}
	addr := startM60Serve(t, dbPath)

	// 裸跑 runMCP：启动默认身份=m60-other/executor（≠绑定 m60-exec）。
	var in bytes.Buffer
	var out, diag bytes.Buffer
	fmt.Fprintf(&in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n")
	fmt.Fprintf(&in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
	fmt.Fprintf(&in, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"aiteam_send","arguments":{"to_role":"controller","body":"m60-mcp"},"_meta":{"session_id":%q,"runtime_scope":"main"}}}`+"\n", m60HostB)
	code := runMCP(context.Background(),
		[]string{"--project", m60Project, "--column", m60Column,
			"--session", m60OtherWin, "--role", "executor"}, addr, &in, &out, &diag)
	if code != 0 {
		t.Fatalf("runMCP = %d（diag: %q）", code, diag.String())
	}
	var lines []string
	for _, ln := range strings.Split(out.String(), "\n") {
		if strings.TrimSpace(ln) != "" {
			lines = append(lines, ln)
		}
	}
	if len(lines) < 2 {
		t.Fatalf("MCP 响应行数 = %d，期望 ≥2（initialize+send）", len(lines))
	}
	var sendResp map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &sendResp); err != nil {
		t.Fatalf("send 响应解析失败: %v（%q）", err, lines[1])
	}
	if er, has := sendResp["error"]; has {
		t.Fatalf("send 协议级错误: %v", er)
	}
	res := sendResp["result"].(map[string]any)
	if res["isError"] == true {
		content := res["content"].([]any)[0].(map[string]any)
		t.Fatalf("send 业务失败: %v", content["text"])
	}
	content := res["content"].([]any)[0].(map[string]any)
	text := content["text"].(string)
	if !strings.Contains(text, "identity="+m60Project+"/"+m60Column+"/"+m60ExecWin+"/executor (bound)") {
		t.Errorf("幕③ 回显尾行缺绑定身份: %q", text)
	}

	// 幕④ sender 记绑定真身（≠启动默认 m60-other——M-61 根治面）。
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("查库开失败: %v", err)
	}
	defer func() { _ = st.Close() }()
	var senderName string
	if err := st.DB.QueryRow(
		`SELECT s.name FROM messages m JOIN sessions s ON s.id = m.sender_session_id
		 WHERE m.kind='direct' ORDER BY m.seq DESC LIMIT 1`,
	).Scan(&senderName); err != nil {
		t.Fatalf("幕④ 查 sender 失败: %v", err)
	}
	if senderName != m60ExecWin {
		t.Errorf("幕④ sender = %q，期望绑定真身 %q（≠启动默认 %q——M-61 根治面）",
			senderName, m60ExecWin, m60OtherWin)
	}
}
