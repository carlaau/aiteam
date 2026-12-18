package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"aiteam/internal/client"
)

// internal/mcp app-only 工具族测试（v0.5.2 Phase 3 T2②，TDD 先红后绿）：
// aiteam_panel_board/mailbox/events 三工具（_meta.ui.visibility=["app"] 模型不可
// 见）+ 点5（板上态工具拒 project/column 覆盖——定位域恒启动默认身份）+ 身份默认
// 值机制在新增工具面（恒启动身份四头）+ events.jsonl 尾窗分页 + 轮询摘要抗时钟
// 漂移（canonical 投影——时钟流逝不入摘要，防每拍空推）。

// ─────────────────────────────────────────────────────────────────────────────
// app-only 标记与 tools/list 面
// ─────────────────────────────────────────────────────────────────────────────

// TestPanelToolsAreAppOnlyInToolsList tools/list：三面板工具带
// _meta.ui.visibility=["app"]（宿主按此过滤不进模型上下文）；Phase 2 四模型工具
// 不带 _meta。
func TestPanelToolsAreAppOnlyInToolsList(t *testing.T) {
	tools := BuildPanelTools(&ToolDeps{})
	if len(tools) != 3 {
		t.Fatalf("BuildPanelTools 工具数 = %d, want 3", len(tools))
	}
	wantNames := map[string]bool{
		"aiteam_panel_board": false, "aiteam_panel_mailbox": false, "aiteam_panel_events": false,
	}
	for _, tl := range tools {
		name := tl.Name
		if _, ok := wantNames[name]; !ok {
			t.Errorf("意外面板工具名 %q", name)
			continue
		}
		wantNames[name] = true
		if tl.Meta == nil {
			t.Errorf("%s 缺 _meta", name)
			continue
		}
		ui, ok := tl.Meta["ui"].(map[string]any)
		if !ok {
			t.Errorf("%s _meta.ui 缺失或非对象: %v", name, tl.Meta["ui"])
			continue
		}
		vis, ok := ui["visibility"].([]string)
		if !ok || len(vis) != 1 || vis[0] != "app" {
			t.Errorf("%s _meta.ui.visibility = %v, want [\"app\"]", name, ui["visibility"])
		}
		if tl.Description == "" {
			t.Errorf("%s 缺 description", name)
		}
		schema, ok := tl.InputSchema["type"].(string)
		if !ok || schema != "object" {
			t.Errorf("%s inputSchema.type = %v, want object", name, tl.InputSchema["type"])
		}
	}
	for name, seen := range wantNames {
		if !seen {
			t.Errorf("BuildPanelTools 缺 %s", name)
		}
	}

	// 协议面全链：tools/list wire 响应里 _meta 落键（json:"_meta"），模型四工具
	// 恒无 _meta 键。
	all := append(BuildTools(&ToolDeps{}), BuildPanelTools(&ToolDeps{})...)
	if len(all) != 7 {
		t.Fatalf("全工具数 = %d, want 7（四模型+三面板）", len(all))
	}
	for _, tl := range all {
		wire, err := json.Marshal(tl)
		if err != nil {
			t.Fatalf("%s 序列化失败: %v", tl.Name, err)
		}
		var m map[string]any
		if err := json.Unmarshal(wire, &m); err != nil {
			t.Fatalf("%s wire 非法: %v", tl.Name, err)
		}
		_, hasMeta := m["_meta"]
		if strings.HasPrefix(tl.Name, "aiteam_panel_") && !hasMeta {
			t.Errorf("%s wire 面缺 _meta 键", tl.Name)
		}
		if !strings.HasPrefix(tl.Name, "aiteam_panel_") && hasMeta {
			t.Errorf("模型工具 %s 不应带 _meta（模型可见面）", tl.Name)
		}
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 点5：面板观测面拒身份覆盖（定位域恒启动默认身份——身份头每请求刷心跳，
// 覆盖=把心跳/观测副作用刷进他栏，Phase 2 P2-2 同源警示的锁死版）
// ─────────────────────────────────────────────────────────────────────────────

// TestPanelToolsRejectIdentityOverride 三面板工具显式传 project/column/session/
// role 任一 = 本地校验 -32602（零网络——假 serve 未被触达即无断言可触发）。
func TestPanelToolsRejectIdentityOverride(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Errorf("身份覆盖参数不应发网络请求")
	}))
	defer ts.Close()
	deps := newToolDeps(t, ts.URL)

	cases := []struct{ tool, args string }{
		{"aiteam_panel_board", `{"project":"p9"}`},
		{"aiteam_panel_board", `{"column":"09"}`},
		{"aiteam_panel_mailbox", `{"column":"09","role":"r9"}`},
		{"aiteam_panel_mailbox", `{"session":"s9"}`},
		{"aiteam_panel_events", `{"project":"p9"}`},
	}
	for _, tc := range cases {
		t.Run(tc.tool+"/"+tc.args, func(t *testing.T) {
			m := callTool(t, deps, tc.tool, tc.args)
			wantInvalidParams(t, m)
			er := m["error"].(map[string]any)
			if msg, _ := er["message"].(string); !strings.Contains(msg, "不接受身份覆盖") {
				t.Errorf("error.message = %q, want 含「不接受身份覆盖」教学句", msg)
			}
		})
	}
}

// TestPanelToolsDescriptionLockIdentity 面板工具 description 带「恒启动身份」
// 契约句（app-only 工具 description 只给宿主面板文档面，但契约句仍锁——防后续
// 批误放开覆盖面）。
func TestPanelToolsDescriptionLockIdentity(t *testing.T) {
	for _, tl := range BuildPanelTools(&ToolDeps{}) {
		if tl.Name == "aiteam_panel_events" {
			continue // 事件工具无 serve 身份面
		}
		if !strings.Contains(tl.Description, "恒启动身份") {
			t.Errorf("%s description 缺「恒启动身份」契约句: %q", tl.Name, tl.Description)
		}
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// aiteam_panel_board：板上态快照（恒启动身份四头+#17 透传）
// ─────────────────────────────────────────────────────────────────────────────

// TestPanelBoardUsesStartupIdentity board 走假 serve：断言 GET /api/v1/status
// query（mode=column+启动默认定位域——显式传被拒后恒落启动身份）与身份四头=启动
// 默认（身份默认值机制在面板工具面的形态：无覆盖参数），响应 data 原样透传。
func TestPanelBoardUsesStartupIdentity(t *testing.T) {
	served := map[string]any{
		"generated_at": "2026-12-13T00:00:00Z",
		"projects":     []any{},
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/status" {
			t.Errorf("path = %q, want /api/v1/status", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("mode") != "column" || q.Get("project") != "proj-a" || q.Get("column") != "05" {
			t.Errorf("query = %v, want mode=column&project=proj-a&column=05（恒启动定位域）", q)
		}
		wantHeader(t, r, "X-Aiteam-Project", "proj-a")
		wantHeader(t, r, "X-Aiteam-Column", "05")
		wantHeader(t, r, "X-Aiteam-Session", "sess")
		wantHeader(t, r, "X-Aiteam-Role", "executor")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprintf(w, `{"data":%s}`, mustJSON(served))
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_panel_board", "{}")
	text := stripIdentityLine(wantToolResult(t, m, false))
	var got map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("text 非合法 JSON: %v（text: %q）", err, text)
	}
	if got["generated_at"] != served["generated_at"] {
		t.Errorf("text = %v, want #17 同构透传 %v", got, served)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// aiteam_panel_mailbox：信箱统计（pending 计数+最近未读摘要，poll 只读版）
// ─────────────────────────────────────────────────────────────────────────────

// TestPanelMailboxStatsShape mailbox 统计形状：pending=seq>位点计数、unread_head
// 最新在前（seq DESC）+body 截断、unread_truncated 截断标记、query=身份合并值+
// limit=500（poll 缺省同源）。
func TestPanelMailboxStatsShape(t *testing.T) {
	longBody := strings.Repeat("长", 300)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/mailbox" {
			t.Errorf("path = %q, want /api/v1/mailbox", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("column") != "05" || q.Get("role") != "executor" || q.Get("session") != "sess" {
			t.Errorf("query = %v, want 启动身份信箱域", q)
		}
		if q.Get("limit") != "500" {
			t.Errorf("limit = %q, want 500（poll 缺省同源）", q.Get("limit"))
		}
		msgs := []string{
			mailboxMsg(1, "旧消息"),
			mailboxMsg(2, "已读二"),
			mailboxMsg(3, "已读三"),
			mailboxMsg(4, "未读四"),
			mailboxMsg(5, longBody),
		}
		fmt.Fprintf(w, `{"data":{"mailbox_position":3,"dialog_position":2,"messages":[%s]}}`,
			strings.Join(msgs, ","))
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_panel_mailbox", "{}")
	text := stripIdentityLine(wantToolResult(t, m, false))
	var got struct {
		MailboxPosition int64 `json:"mailbox_position"`
		DialogPosition  int64 `json:"dialog_position"`
		Pending         int64 `json:"pending"`
		Window          int   `json:"window"`
		UnreadHead      []struct {
			Seq  int64  `json:"seq"`
			Body string `json:"body"`
		} `json:"unread_head"`
		UnreadTruncated bool `json:"unread_truncated"`
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("text 非合法 JSON: %v\ntext: %s", err, text)
	}
	if got.MailboxPosition != 3 || got.DialogPosition != 2 {
		t.Errorf("位点 = %d/%d, want 3/2", got.MailboxPosition, got.DialogPosition)
	}
	if got.Pending != 2 {
		t.Errorf("pending = %d, want 2（seq 4/5 > 位点 3）", got.Pending)
	}
	if got.Window != 5 {
		t.Errorf("window = %d, want 5（拉取窗内消息数）", got.Window)
	}
	if len(got.UnreadHead) != 2 {
		t.Fatalf("unread_head 数 = %d, want 2（seq 4/5）", len(got.UnreadHead))
	}
	if got.UnreadHead[0].Seq != 5 || got.UnreadHead[1].Seq != 4 {
		t.Errorf("unread_head 序 = %d,%d, want 5,4（最新在前）", got.UnreadHead[0].Seq, got.UnreadHead[1].Seq)
	}
	if got.UnreadHead[0].Body != strings.Repeat("长", 200)+"…" {
		t.Errorf("unread_head[0].body rune 数 = %d, want 201（截 200+省略号）",
			len([]rune(got.UnreadHead[0].Body)))
	}
	if got.UnreadHead[1].Body != "未读四" {
		t.Errorf("unread_head[1].body = %q, want 未读四", got.UnreadHead[1].Body)
	}
	if got.UnreadTruncated {
		t.Errorf("unread_truncated = true, want false（2≤20 未截断）")
	}
}

// TestPanelMailboxStatsTruncationFlag 未读超摘要窗（20）=unread_head 恰 20 条+
// unread_truncated=true。
func TestPanelMailboxStatsTruncationFlag(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var msgs []string
		for seq := 1; seq <= 25; seq++ {
			msgs = append(msgs, mailboxMsg(int64(seq), fmt.Sprintf("消息%d", seq)))
		}
		fmt.Fprintf(w, `{"data":{"mailbox_position":0,"dialog_position":0,"messages":[%s]}}`,
			strings.Join(msgs, ","))
	}))
	defer ts.Close()

	m := callTool(t, newToolDeps(t, ts.URL), "aiteam_panel_mailbox", "{}")
	text := stripIdentityLine(wantToolResult(t, m, false))
	var got struct {
		Pending    int64 `json:"pending"`
		UnreadHead []struct {
			Seq int64 `json:"seq"`
		} `json:"unread_head"`
		UnreadTruncated bool `json:"unread_truncated"`
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("text 非合法 JSON: %v", err)
	}
	if got.Pending != 25 {
		t.Errorf("pending = %d, want 25（位点 0）", got.Pending)
	}
	if len(got.UnreadHead) != 20 {
		t.Errorf("unread_head 数 = %d, want 20（摘要窗上限）", len(got.UnreadHead))
	}
	if got.UnreadHead[0].Seq != 25 {
		t.Errorf("unread_head[0].seq = %d, want 25（最新在前）", got.UnreadHead[0].Seq)
	}
	if !got.UnreadTruncated {
		t.Errorf("unread_truncated = false, want true（25>20）")
	}
}

// mailboxMsg 信箱消息夹具行（#10 消息行六键形态）。
func mailboxMsg(seq int64, body string) string {
	return fmt.Sprintf(`{"seq":%d,"kind":"direct","level":"normal","body":%q,`+
		`"sender":{"session":"other","role":"controller","column":"05"},`+
		`"created_at":"2026-12-13T00:00:0%dZ"}`, seq, body, seq%10)
}

// ─────────────────────────────────────────────────────────────────────────────
// aiteam_panel_events：事件流尾窗（--events-file 直读+分页）
// ─────────────────────────────────────────────────────────────────────────────

// writeEventsFixture 事件文件夹具：n 行事件（ts=序号可辨）。
func writeEventsFixture(t *testing.T, n int) string {
	t.Helper()
	var lines []string
	for i := 1; i <= n; i++ {
		lines = append(lines, fmt.Sprintf(`{"ts":"T%03d","project":"proj-a","tool":"Edit","summary":"事件%d"}`, i, i))
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("写事件夹具失败: %v", err)
	}
	return path
}

// TestPanelEventsTailWindowPagination 事件尾窗：缺省=末 100 行全量窗；分页
// page/limit 窗口数学（page=2,limit=2 于 5 行文件=第 2~3 行，时序保持）；
// malformed 行计数不进 events；越界页=空窗不报错。
func TestPanelEventsTailWindowPagination(t *testing.T) {
	path := writeEventsFixture(t, 5)
	deps := &ToolDeps{Client: client.NewClient("http://127.0.0.1:1", "", mcpDefaultIdentity),
		Identity: mcpDefaultIdentity, EventsFile: path}

	// 缺省窗：5 行全量，时序保持。
	m := callTool(t, deps, "aiteam_panel_events", "{}")
	text := stripIdentityLine(wantToolResult(t, m, false))
	var got struct {
		Path      string            `json:"path"`
		Total     int               `json:"total"`
		Page      int               `json:"page"`
		Limit     int               `json:"limit"`
		Pages     int               `json:"pages"`
		Malformed int               `json:"malformed"`
		Events    []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("text 非合法 JSON: %v\ntext: %s", err, text)
	}
	if got.Total != 5 || got.Page != 1 || got.Limit != 100 || got.Pages != 1 || len(got.Events) != 5 {
		t.Errorf("缺省窗 = %+v, want total=5 page=1 limit=100 pages=1 events=5", got)
	}
	var first struct {
		Ts string `json:"ts"`
	}
	if err := json.Unmarshal(got.Events[0], &first); err != nil || first.Ts != "T001" {
		t.Errorf("events[0] = %s, want T001（时序保持）", got.Events[0])
	}
	if got.Path != path {
		t.Errorf("path = %q, want %q（回显定位路径）", got.Path, path)
	}

	// 分页：page=2,limit=2 → 第 2~3 行（窗=Math：total5, 窗=[5-4,5-2)=[1,3)）。
	m = callTool(t, deps, "aiteam_panel_events", `{"page":2,"limit":2}`)
	text = wantToolResult(t, m, false)
	got = struct {
		Path      string            `json:"path"`
		Total     int               `json:"total"`
		Page      int               `json:"page"`
		Limit     int               `json:"limit"`
		Pages     int               `json:"pages"`
		Malformed int               `json:"malformed"`
		Events    []json.RawMessage `json:"events"`
	}{}
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("分页 text 非法: %v", err)
	}
	if got.Pages != 3 {
		t.Errorf("pages = %d, want 3（ceil(5/2)）", got.Pages)
	}
	if len(got.Events) != 2 {
		t.Fatalf("page2 窗行数 = %d, want 2", len(got.Events))
	}
	var e0, e1 struct {
		Ts string `json:"ts"`
	}
	_ = json.Unmarshal(got.Events[0], &e0)
	_ = json.Unmarshal(got.Events[1], &e1)
	if e0.Ts != "T002" || e1.Ts != "T003" {
		t.Errorf("page2 窗 = %s,%s, want T002,T003", e0.Ts, e1.Ts)
	}

	// 越界页：空窗不报错。
	m = callTool(t, deps, "aiteam_panel_events", `{"page":9,"limit":2}`)
	text = wantToolResult(t, m, false)
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("越界页 text 非法: %v", err)
	}
	if len(got.Events) != 0 {
		t.Errorf("越界页 events = %d, want 0（空窗）", len(got.Events))
	}
}

// TestPanelEventsMalformedPagination malformed×分页交互：窗界与 Pages 必须
// 以可解析行数为基数（Total=可解析行数，malformed 独立观测键）——物理行
// 基数切可解析切片会越界 panic（审查 P1-1：events.jsonl 驻留坏行时面板
// 缺省调用每调必崩+宿主重启重连再崩=崩溃循环）。
func TestPanelEventsMalformedPagination(t *testing.T) {
	// 12 物理行=10 合法+2 malformed（第 3、8 合法行后各混入一行坏行）。
	var lines []string
	for i := 1; i <= 10; i++ {
		lines = append(lines, fmt.Sprintf(`{"ts":"T%03d","project":"proj-a","tool":"Edit","summary":"事件%d"}`, i, i))
		if i == 3 || i == 8 {
			lines = append(lines, "not-a-json-line{{{")
		}
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("写事件夹具失败: %v", err)
	}
	deps := &ToolDeps{Client: client.NewClient("http://127.0.0.1:1", "", mcpDefaultIdentity),
		Identity: mcpDefaultIdentity, EventsFile: path}

	var got struct {
		Total     int               `json:"total"`
		Pages     int               `json:"pages"`
		Malformed int               `json:"malformed"`
		Events    []json.RawMessage `json:"events"`
	}
	// 缺省窗（page=1,limit=5）：最新 5 条合法行，不 panic。
	m := callTool(t, deps, "aiteam_panel_events", `{"page":1,"limit":5}`)
	text := stripIdentityLine(wantToolResult(t, m, false))
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("text 非合法 JSON: %v\ntext: %s", err, text)
	}
	if got.Total != 10 || got.Malformed != 2 || got.Pages != 2 {
		t.Errorf("账面 = total=%d malformed=%d pages=%d, want 10/2/2（可解析行数基数）", got.Total, got.Malformed, got.Pages)
	}
	if len(got.Events) != 5 {
		t.Fatalf("缺省窗 events = %d, want 5", len(got.Events))
	}
	var first struct {
		Ts string `json:"ts"`
	}
	if err := json.Unmarshal(got.Events[4], &first); err != nil || first.Ts != "T010" {
		t.Errorf("events[4] = %s, want T010（最新合法行）", got.Events[4])
	}

	// 中间窗（page=2）：窗=[10-10,10-5)=[0,5)——首 5 条合法行 T001~T005。
	m = callTool(t, deps, "aiteam_panel_events", `{"page":2,"limit":5}`)
	text = wantToolResult(t, m, false)
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("text 非合法 JSON: %v\ntext: %s", err, text)
	}
	if len(got.Events) != 5 {
		t.Fatalf("中间窗 events = %d, want 5", len(got.Events))
	}
	if err := json.Unmarshal(got.Events[0], &first); err != nil || first.Ts != "T001" {
		t.Errorf("events[0] = %s, want T001（窗基=可解析行数，无 malformed 错位）", got.Events[0])
	}

	// 越界页（page=3）：空窗不报错。
	m = callTool(t, deps, "aiteam_panel_events", `{"page":3,"limit":5}`)
	text = wantToolResult(t, m, false)
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("text 非合法 JSON: %v\ntext: %s", err, text)
	}
	if len(got.Events) != 0 {
		t.Errorf("越界页 events = %d, want 0（空窗）", len(got.Events))
	}
}

// TestPanelEventsValidationAndMissing limit/page 参数面：limit≤0/limit>1000/
// page≤0 = -32602（本地校验零读盘）；路径已定位但文件尚未创建=空窗非错
// （首事件落盘前的合法空态）。
func TestPanelEventsValidationAndMissing(t *testing.T) {
	deps := &ToolDeps{Client: client.NewClient("http://127.0.0.1:1", "", mcpDefaultIdentity),
		Identity: mcpDefaultIdentity, EventsFile: filepath.Join(t.TempDir(), "not-yet.jsonl")}

	for _, args := range []string{`{"limit":0}`, `{"limit":-1}`, `{"limit":1001}`, `{"page":0}`, `{"page":-1}`} {
		m := callTool(t, deps, "aiteam_panel_events", args)
		wantInvalidParams(t, m)
	}

	m := callTool(t, deps, "aiteam_panel_events", "{}")
	text := stripIdentityLine(wantToolResult(t, m, false))
	var got struct {
		Total  int               `json:"total"`
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("空态 text 非法: %v", err)
	}
	if got.Total != 0 || len(got.Events) != 0 {
		t.Errorf("未建文件空态 = %+v, want 全空", got)
	}
}

// TestPanelEventsUnresolvedSourceDegraded 事件源未定位（--events-file 未给+cwd
// 下探未命中）= isError:true +「事件源未定位」降级文案（面板区C 降级依据，
// 不阻断其余两分区口径）。
func TestPanelEventsUnresolvedSourceDegraded(t *testing.T) {
	deps := &ToolDeps{Client: client.NewClient("http://127.0.0.1:1", "", mcpDefaultIdentity),
		Identity: mcpDefaultIdentity, EventsFile: ""}
	// 测试 cwd=internal/mcp，无 .aiteam/events.jsonl（仓内运行时态不在包目录）。
	m := callTool(t, deps, "aiteam_panel_events", "{}")
	text := wantToolResult(t, m, true)
	if !strings.Contains(text, "事件源未定位") {
		t.Errorf("text = %q, want 含「事件源未定位」降级文案", text)
	}
}

// TestPanelEventsCwdProbeFallback --events-file 缺省=cwd 下探 .aiteam/
// events.jsonl（回落链②）：os.Chdir 隔离域内布点后命中（探毕还原）。
func TestPanelEventsCwdProbeFallback(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".aiteam"), 0o755); err != nil {
		t.Fatalf("建 .aiteam 失败: %v", err)
	}
	path := filepath.Join(root, ".aiteam", "events.jsonl")
	if err := os.WriteFile(path, []byte(`{"ts":"T","tool":"Edit"}`+"\n"), 0o644); err != nil {
		t.Fatalf("写事件失败: %v", err)
	}
	origWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("取 cwd 失败: %v", err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatalf("chdir 失败: %v", err)
	}
	defer func() { _ = os.Chdir(origWd) }()

	deps := &ToolDeps{Client: client.NewClient("http://127.0.0.1:1", "", mcpDefaultIdentity),
		Identity: mcpDefaultIdentity, EventsFile: ""}
	m := callTool(t, deps, "aiteam_panel_events", "{}")
	text := stripIdentityLine(wantToolResult(t, m, false))
	var got struct {
		Path   string            `json:"path"`
		Total  int               `json:"total"`
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("text 非法: %v", err)
	}
	if got.Path != path || got.Total != 1 || len(got.Events) != 1 {
		t.Errorf("cwd 回落 = path:%q total:%d events:%d, want 命中 %q total 1", got.Path, got.Total, len(got.Events), path)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 轮询摘要抗时钟漂移（canonical 投影——点4 配套：serve 摘要不含时钟流逝面）
// ─────────────────────────────────────────────────────────────────────────────

// TestServeDigestIgnoresClockChurn 同一逻辑态下 generated_at/last_seen_at/
// lost_for_sec/sentinel_last_hit_at 流逝不改变摘要（防每拍空推）；pending 变更
// 改变摘要（真变更必推）。
func TestServeDigestIgnoresClockChurn(t *testing.T) {
	var calls atomic.Int64
	var mutatePending atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		pending := int64(2)
		if mutatePending.Load() {
			pending = 7
		}
		switch r.URL.Path {
		case "/api/v1/status":
			// 每次调用时钟面全变：generated_at/last_seen_at/lost_for_sec/
			// sentinel_last_hit_at 逐次不同；语义面（pending/position/sentinel/
			// alive/unread/latest.seq）恒定（除 mutatePending 翻转）。
			fmt.Fprintf(w, `{"data":{"generated_at":"clock-%d","projects":[{"code":"proj-a","columns":[{"code":"05",`+
				`"mailboxes":[{"role":"executor","pending":%d,"position":3,"sentinel":"alive","latest":{"seq":5,"level":"normal","created_at":"c-%d"}}]}],`+
				`"sessions":[{"name":"sess","alive":true,"unread_mailbox":2,"unread_dialog":1,"last_seen_at":"ls-%d","lost_for_sec":%d,"sentinel_last_hit_at":"h-%d"}]}]},"block_unreceipted":[]}`,
				n, pending, n, n, n, n)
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
	if sig1 != sig2 {
		t.Errorf("时钟流逝改变摘要（每拍空推风险）:\n%s\n%s", sig1, sig2)
	}
	mutatePending.Store(true)
	sig3, err := deps.ServeDigest(context.Background())
	if err != nil {
		t.Fatalf("ServeDigest 三次失败: %v", err)
	}
	if sig3 == sig1 {
		t.Errorf("pending 变更未改变摘要（真变更漏推）")
	}
}
