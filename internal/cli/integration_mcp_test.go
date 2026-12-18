package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"aiteam/internal/assets"
	"aiteam/internal/mcp"
)

// MCP stdio 直调 E2E 全链（v0.5.2 Phase 2 T4，纯测试收口零实现代码）：模拟
// MCP 客户端对 `aiteam mcp` 做交互式 stdio 直调，九步动线按序断言。形态跟随
// integration_b2_test.go 仓惯例（真 serve+真 store in-process——startRegTestServer
// 临时文件库，runMCP 注入 IO 管道即 cli/mcp.go 预留的端到端测试位），是「构建
// 真二进制+临时 serve+spawn 两进程手工形态」的等价替代物：协议字节流从
// io.Pipe 进出与真进程 stdio 同构，仅进程边界换 goroutine。
//
// 九步与断言对照（任务书 T4 口径）：
//
//	步① initialize                protocolVersion 回显+serverInfo.name=aiteam+capabilities.tools
//	步② notifications/initialized  零响应（顺序面证明：下一响应 id 恰=下一请求 id）
//	步③ tools/list                四工具名齐+schema 结构抽验（required 字段）
//	步④ tools/call aiteam_send    isError=false+落格确认（send OK seq=N 落格=域/栏目/角色）
//	步⑤ tools/call aiteam_poll    信箱格收到 e2e-hello（body/seq/kind 全验+位点零推进）
//	步⑥ tools/call aiteam_ack     位点推进（OK position=seq）
//	步⑦ tools/call aiteam_status  板上态 JSON（#17 同构：mailboxes pending=0 position=seq）
//	步⑧ tools/call 缺 body        -32602 协议错误（本地校验面，零网络）
//	步⑨ 收场                      stdin EOF→退 0+stderr 诊断安静面（全链无畸形行）
//
// 身份域隔离：MCP 实例身份四参挂独立 e2ep 项目域（startRegTestServer
// extraProjects 同款 seed=e2ep+引导栏目同 code），与引导域零交叉；serve 为
// httptest 临时面（临时文件库），生产 8310 零触碰（测试面全隔离红线）。
func TestIntegrationMCPStdioFullChain(t *testing.T) {
	addr := startRegTestServer(t, "e2ep")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// stdio 直调装配：in/out 双 io.Pipe（同步管道天然保序——写阻塞至读方消费，
	// 服务端串行处理，故「第 N 次读恰为第 N 个带 id 请求的响应」）；diag 注入
	// bytes.Buffer 供 stderr 安静面断言；退出码经 channel 主协程收取。
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var diag bytes.Buffer
	args := integArgs("e2ep", regAuthColumn, "e2e-s", "executor")
	codeCh := make(chan int, 1)
	go func() { codeCh <- runMCP(ctx, args, addr, inR, outW, &diag) }()
	t.Cleanup(func() { _ = inW.Close(); _ = outW.Close() })
	br := bufio.NewReader(outR)

	writeLine := func(line string) {
		t.Helper()
		if _, err := inW.Write([]byte(line + "\n")); err != nil {
			t.Fatalf("写 stdin 失败: %v", err)
		}
	}
	// readResp 读下一响应行并验 wire 面基形（jsonrpc=2.0+id 恰等）：wantID 传
	// 下一请求的 id 字面——通知/畸形行若产生多余响应会在此错位暴露。
	readResp := func(stage, wantID string) map[string]json.RawMessage {
		t.Helper()
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("%s 读响应行失败: %v（diag: %q）", stage, err, diag.String())
		}
		var resp map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("%s 响应非合法 JSON: %v\n行: %s", stage, err, line)
		}
		if got := strings.TrimSpace(string(resp["jsonrpc"])); got != `"2.0"` {
			t.Errorf("%s 响应 jsonrpc = %s, want \"2.0\"", stage, got)
		}
		if got := strings.TrimSpace(string(resp["id"])); got != wantID {
			t.Fatalf("%s 响应 id = %s, want %s（顺序错位=通知/畸形行产生了多余响应）\n行: %s",
				stage, got, wantID, line)
		}
		t.Logf("%s PASS 响应: %s", stage, strings.TrimSpace(line))
		return resp
	}

	// ── 步① initialize：握手三要素（版本回显/服务标识/工具能力声明）。──
	writeLine(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	resp := readResp("步①initialize", "1")
	var initResp struct {
		Result struct {
			ProtocolVersion string         `json:"protocolVersion"`
			Capabilities    map[string]any `json:"capabilities"`
			ServerInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp["result"], &initResp.Result); err != nil {
		t.Fatalf("步① result 解析失败: %v", err)
	}
	if initResp.Result.ProtocolVersion != "2025-06-18" {
		t.Errorf("步① protocolVersion = %q, want 客户端版本回显", initResp.Result.ProtocolVersion)
	}
	if initResp.Result.ServerInfo.Name != "aiteam" || initResp.Result.ServerInfo.Version == "" {
		t.Errorf("步① serverInfo = %+v, want name=aiteam+仓内版本", initResp.Result.ServerInfo)
	}
	if _, ok := initResp.Result.Capabilities["tools"]; !ok {
		t.Errorf("步① capabilities 缺 tools 键: %+v", initResp.Result.Capabilities)
	}

	// ── 步② notifications/initialized：通知零响应。断言=顺序面：不发 id，紧
	//     接步③的 id=2 响应必须最先到达（通知若回了话会先到而错位）。──
	writeLine(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	// ── 步③ tools/list：七工具名齐（四模型+三 app-only 面板工具，Phase 3 T2②
	//     基线）+schema 抽验。──
	writeLine(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	resp = readResp("步③tools/list", "2")
	var listResp struct {
		Result struct {
			Tools []mcp.Tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp["result"], &listResp.Result); err != nil {
		t.Fatalf("步③ result 解析失败: %v", err)
	}
	tools := listResp.Result.Tools
	if len(tools) != 7 {
		t.Fatalf("步③ 工具数 = %d, want 7（send/poll/ack/status+panel 三 app-only）", len(tools))
	}
	names := make([]string, 0, len(tools))
	byName := make(map[string]mcp.Tool, len(tools))
	for _, tl := range tools {
		names = append(names, tl.Name)
		byName[tl.Name] = tl
	}
	if want := "aiteam_send aiteam_poll aiteam_ack aiteam_status" +
		" aiteam_panel_board aiteam_panel_mailbox aiteam_panel_events"; strings.Join(names, " ") != want {
		t.Errorf("步③ 工具名序 = %v, want %q", names, want)
	}
	// required 抽验：send 必填=to_role+body、ack 必填=seq（tools/list wire 面的
	// schema 结构是宿主表单生成的唯一依据，抽两处代表性必填面）。
	for name, wantReq := range map[string]string{
		"aiteam_send": "to_role body",
		"aiteam_ack":  "seq",
	} {
		tl, ok := byName[name]
		if !ok {
			t.Fatalf("步③ 缺工具 %s", name)
		}
		if tl.InputSchema["type"] != "object" {
			t.Errorf("步③ %s schema type = %v, want object", name, tl.InputSchema["type"])
		}
		reqs, _ := tl.InputSchema["required"].([]any)
		got := make([]string, 0, len(reqs))
		for _, r := range reqs {
			got = append(got, fmt.Sprint(r))
		}
		if strings.Join(got, " ") != wantReq {
			t.Errorf("步③ %s required = %v, want %q", name, got, wantReq)
		}
	}

	// ── 步④ tools/call aiteam_send：落格确认（isError=false+结果行含 seq 与
	//     落格三元组——身份默认值机制下 to_role/body 全显式、身份四参落启动默认）。──
	writeLine(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"aiteam_send",` +
		`"arguments":{"to_role":"executor","body":"e2e-hello"}}}`)
	resp = readResp("步④send", "3")
	text := toolCallText(t, "步④send", resp, false)
	if !strings.Contains(text, "send OK seq=") || !strings.Contains(text, "落格=e2ep/"+regAuthColumn+"/executor") {
		t.Errorf("步④ send 结果行 = %q, want 含 seq 与落格=e2ep/%s/executor", text, regAuthColumn)
	}
	m := regexp.MustCompile(`seq=(\d+)`).FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("步④ send 结果行无 seq 可循: %q", text)
	}
	seq := m[1]

	// ── 步⑤ tools/call aiteam_poll：serve 侧信箱格核收（body/seq/kind 逐键 +
	//     mailbox_position=0 幂等零位点推进）。──
	writeLine(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"aiteam_poll","arguments":{}}}`)
	resp = readResp("步⑤poll", "4")
	text = toolCallText(t, "步⑤poll", resp, false)
	// M-60 T6：2xx 结果尾行带 identity=… 回显——JSON 对拍面剥尾行。
	if i := strings.LastIndex(text, "\nidentity="); i >= 0 {
		text = text[:i]
	}
	var pollData struct {
		MailboxPosition int64 `json:"mailbox_position"`
		Messages        []struct {
			Seq  int64  `json:"seq"`
			Kind string `json:"kind"`
			Body string `json:"body"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(text), &pollData); err != nil {
		t.Fatalf("步⑤ poll text 非合法 #10 JSON: %v\ntext: %s", err, text)
	}
	if pollData.MailboxPosition != 0 {
		t.Errorf("步⑤ mailbox_position = %d, want 0（poll 幂等零位点推进）", pollData.MailboxPosition)
	}
	if len(pollData.Messages) != 1 {
		t.Fatalf("步⑤ messages 数 = %d, want 1（恰好收到步④那条）", len(pollData.Messages))
	}
	if pollData.Messages[0].Body != "e2e-hello" || pollData.Messages[0].Kind != "direct" {
		t.Errorf("步⑤ 信箱消息 = %+v, want kind=direct body=e2e-hello", pollData.Messages[0])
	}
	if fmt.Sprint(pollData.Messages[0].Seq) != seq {
		t.Errorf("步⑤ 信箱 seq = %d, want %s（与步④落格 seq 一致）", pollData.Messages[0].Seq, seq)
	}

	// ── 步⑥ tools/call aiteam_ack：位点推进到步④ seq（结果行与 cli ack 成功
	//     行同源形态）。──
	writeLine(fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"aiteam_ack",`+
		`"arguments":{"seq":%s}}}`, seq))
	resp = readResp("步⑥ack", "5")
	text = toolCallText(t, "步⑥ack", resp, false)
	// M-60 T6：2xx 结果尾行带 identity=… 回显——业务面断言剥尾行。
	if want := fmt.Sprintf("OK position=%s", seq); strings.SplitN(text, "\n", 2)[0] != want {
		t.Errorf("步⑥ ack 结果行 = %q, want %q（位点=信箱最大可见）", text, want)
	}

	// ── 步⑦ tools/call aiteam_status：板上态 JSON（#17 同构透传）：e2ep/c01
	//     定位域下 executor 信箱行 pending=0、position=步④ seq——位点推进反映到
	//     板面即「板上态」断言。──
	writeLine(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"aiteam_status","arguments":{}}}`)
	resp = readResp("步⑦status", "6")
	text = toolCallText(t, "步⑦status", resp, false)
	// M-60 T6：JSON 对拍面剥回显尾行。
	if i := strings.LastIndex(text, "\nidentity="); i >= 0 {
		text = text[:i]
	}
	var statusData struct {
		GeneratedAt string `json:"generated_at"`
		Projects    []struct {
			Code    string `json:"code"`
			Columns []struct {
				Code      string `json:"code"`
				Mailboxes []struct {
					Role     string `json:"role"`
					Pending  int64  `json:"pending"`
					Position int64  `json:"position"`
				} `json:"mailboxes"`
			} `json:"columns"`
		} `json:"projects"`
	}
	if err := json.Unmarshal([]byte(text), &statusData); err != nil {
		t.Fatalf("步⑦ status text 非合法 #17 JSON: %v\ntext: %s", err, text)
	}
	if statusData.GeneratedAt == "" || len(statusData.Projects) != 1 {
		t.Fatalf("步⑦ 板面缺 generated_at 或 projects≠1: %+v", statusData)
	}
	pj, col := statusData.Projects[0], statusData.Projects[0].Columns[0]
	if pj.Code != "e2ep" || col.Code != regAuthColumn {
		t.Fatalf("步⑦ 定位域 = %s/%s, want e2ep/%s", pj.Code, col.Code, regAuthColumn)
	}
	var board *struct {
		Role     string
		Pending  int64
		Position int64
	}
	for i := range col.Mailboxes {
		if col.Mailboxes[i].Role == "executor" {
			board = &struct {
				Role     string
				Pending  int64
				Position int64
			}{col.Mailboxes[i].Role, col.Mailboxes[i].Pending, col.Mailboxes[i].Position}
		}
	}
	if board == nil {
		t.Fatalf("步⑦ 板面缺 executor 信箱行: %+v", col.Mailboxes)
	}
	if board.Pending != 0 || fmt.Sprint(board.Position) != seq {
		t.Errorf("步⑦ executor 信箱行 pending=%d position=%d, want pending=0 position=%s（ack 后板上态）",
			board.Pending, board.Position, seq)
	}

	// ── 步⑧ tools/call aiteam_send 缺 body：本地校验面 -32602（不发网络——
	//     error 响应且 result 缺键，message 指明缺参）。──
	writeLine(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"aiteam_send",` +
		`"arguments":{"to_role":"executor"}}}`)
	resp = readResp("步⑧缺body", "7")
	var errResp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(resp["error"]), &errResp.Error); err != nil || errResp.Error == nil {
		t.Fatalf("步⑧ 缺 body 应得协议级 error, 实得: %s", string(resp["error"]))
	}
	if errResp.Error.Code != -32602 || !strings.Contains(errResp.Error.Message, "body") {
		t.Errorf("步⑧ error = code:%d msg:%q, want -32602 且 message 指明缺 body", errResp.Error.Code, errResp.Error.Message)
	}
	if _, ok := resp["result"]; ok {
		t.Errorf("步⑧ 协议错误响应不应带 result 键: %s", string(resp["result"]))
	}

	// ── 步⑨ 收场：stdin EOF→serve 正常收场退 0；stderr 诊断安静面（全链无
	//     畸形行=diag 零字节）。──
	if err := inW.Close(); err != nil {
		t.Fatalf("关 stdin 失败: %v", err)
	}
	select {
	case code := <-codeCh:
		if code != 0 {
			t.Errorf("mcp 主环退出码 = %d, want 0（EOF=正常收场）", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("stdin EOF 后 mcp 主环 10s 未退（serve 循环 EOF 收场失灵）")
	}
	if diag.Len() != 0 {
		t.Errorf("stderr 诊断 = %q, want 空（全链无畸形行，stdio 协议通道安静面）", diag.String())
	}
}

// toolCallText tools/call 成功响应的 text 段提取（content 恒恰一 text 段+
// isError 期望断言——九步动线的共性取数面收敛于此）。
func toolCallText(t *testing.T, stage string, resp map[string]json.RawMessage, wantIsError bool) string {
	t.Helper()
	var callResp struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp["result"], &callResp.Result); err != nil {
		t.Fatalf("%s result 解析失败: %v（raw: %s）", stage, err, string(resp["result"]))
	}
	if callResp.Result.IsError != wantIsError {
		t.Errorf("%s isError = %v, want %v（text: %q）", stage, callResp.Result.IsError, wantIsError, callResp.Result.Content)
	}
	if len(callResp.Result.Content) != 1 || callResp.Result.Content[0].Type != "text" {
		t.Fatalf("%s content = %+v, want 恰一 text 段", stage, callResp.Result.Content)
	}
	return callResp.Result.Content[0].Text
}

// ─────────────────────────────────────────────────────────────────────────────
// Phase 3 T2 资源面 stdio 直调全链（验收主证，plan §二第二行）
// ─────────────────────────────────────────────────────────────────────────────

// syncBuffer 并发安全 diag 缓冲（轮询 goroutine 与主循环并发写 stderr）。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestIntegrationMCPResourcesChain 资源面直调全链（v0.5.2 Phase 3 T2 验收主证）：
// 真 serve 夹具+runMCP 注入 pipe（temp events.jsonl 注入事件源），动线=
// initialize（capabilities.resources.subscribe 声明）→tools/list（四模型工具+
// 三 app-only 带 _meta 标记）→tools/call 抽验（四模型工具+app-only 抽验）→
// resources/list→resources/subscribe→events 注入→收 notifications/resources/
// updated→resources/read（mimeType=text/html;profile=mcp-app+内容=embed 源）→
// unsubscribe 后窗口期零新通知→EOF 收场。轮询间隔经 PollIntervalOverride 窄门
// 注入短值（M-52 P3① 注入口——生产默认 5s 真拍不可观测，测试时长收敛），事件
// 推送等待窗 3s 留足数拍裕量。
func TestIntegrationMCPResourcesChain(t *testing.T) {
	addr := startRegTestServer(t, "e2er")
	dir := t.TempDir()
	evPath := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(evPath, []byte(`{"ts":"T001","tool":"init","summary":"初始行"}`+"\n"), 0o644); err != nil {
		t.Fatalf("写事件夹具失败: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// M-52 P3① 注入口兑现：窄门注入短拍（原生产 5s 真拍→测试等 15s 观测窗；
	// 注入后单拍 100ms，步⑪ 等待窗 15s→3s，测试时长收敛且真拍 diff 推送同证据面）。
	oldOverride := mcp.PollIntervalOverride
	mcp.PollIntervalOverride = 100 * time.Millisecond
	t.Cleanup(func() { mcp.PollIntervalOverride = oldOverride })

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	diag := &syncBuffer{}
	args := append(integArgs("e2er", regAuthColumn, "e2e-panel", "executor"), "--events-file", evPath)
	codeCh := make(chan int, 1)
	go func() { codeCh <- runMCP(ctx, args, addr, inR, outW, diag) }()
	t.Cleanup(func() { _ = inW.Close(); _ = outW.Close() })

	// 常驻读协程：响应/通知行泵进缓冲 channel（通知与响应交织面统一排队，顺序
	// 消费不丢行——读侧单消费者即测试协程）。
	lines := make(chan string, 128)
	go func() {
		br := bufio.NewReader(outR)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				close(lines)
				return
			}
			lines <- line
		}
	}()
	writeLine := func(line string) {
		t.Helper()
		if _, err := inW.Write([]byte(line + "\n")); err != nil {
			t.Fatalf("写 stdin 失败: %v", err)
		}
	}
	readLineC := func(stage string, timeout time.Duration) (string, bool) {
		t.Helper()
		if timeout <= 0 {
			return "", false
		}
		select {
		case line, ok := <-lines:
			if !ok {
				return "", false
			}
			return line, true
		case <-time.After(timeout):
			return "", false
		}
	}
	// readRespC 读到 id 恰等的响应（途中通知行如实记账不误判）。
	readRespC := func(stage, wantID string) map[string]json.RawMessage {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			line, ok := readLineC(stage, time.Until(deadline))
			if !ok {
				t.Fatalf("%s 读响应超时/流关闭（diag: %q）", stage, diag.String())
			}
			var resp map[string]json.RawMessage
			if err := json.Unmarshal([]byte(line), &resp); err != nil {
				t.Fatalf("%s 响应非合法 JSON: %v\n行: %s", stage, err, line)
			}
			if _, isNote := resp["method"]; isNote {
				t.Logf("%s 途中收通知（记账不误判）: %s", stage, strings.TrimSpace(line))
				continue
			}
			if got := strings.TrimSpace(string(resp["id"])); got != wantID {
				t.Fatalf("%s 响应 id = %s, want %s\n行: %s", stage, got, wantID, line)
			}
			t.Logf("%s PASS 响应: %s", stage, strings.TrimSpace(line))
			return resp
		}
	}

	// ── 步① initialize：capabilities.resources.subscribe 声明断言。──
	writeLine(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	resp := readRespC("步①initialize", "1")
	var initResp struct {
		Result struct {
			ProtocolVersion string         `json:"protocolVersion"`
			Capabilities    map[string]any `json:"capabilities"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp["result"], &initResp.Result); err != nil {
		t.Fatalf("步① result 解析失败: %v", err)
	}
	if initResp.Result.ProtocolVersion != "2025-06-18" {
		t.Errorf("步① protocolVersion = %q, want 回显", initResp.Result.ProtocolVersion)
	}
	rc, ok := initResp.Result.Capabilities["resources"].(map[string]any)
	if !ok {
		t.Fatalf("步① capabilities 缺 resources 段: %+v", initResp.Result.Capabilities)
	}
	if v, ok := rc["subscribe"].(bool); !ok || !v {
		t.Errorf("步① capabilities.resources = %v, want {subscribe:true}", rc)
	}
	t.Logf("步① PASS capabilities.resources.subscribe 声明在位")

	// ── 步② notifications/initialized：通知零响应（顺序面=步③ 首行 id 恰 2）。──
	writeLine(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	// ── 步③ tools/list：七工具（四模型无 _meta+三面板 _meta.ui.visibility=["app"]）。──
	writeLine(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	resp = readRespC("步③tools/list", "2")
	var listResp struct {
		Result struct {
			Tools []mcp.Tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp["result"], &listResp.Result); err != nil {
		t.Fatalf("步③ result 解析失败: %v", err)
	}
	if len(listResp.Result.Tools) != 7 {
		t.Fatalf("步③ 工具数 = %d, want 7", len(listResp.Result.Tools))
	}
	modelCount, panelCount := 0, 0
	for _, tl := range listResp.Result.Tools {
		if strings.HasPrefix(tl.Name, "aiteam_panel_") {
			panelCount++
			ui, ok := tl.Meta["ui"].(map[string]any)
			if !ok {
				t.Errorf("步③ %s _meta.ui 缺失: %+v", tl.Name, tl.Meta)
				continue
			}
			vis, ok := ui["visibility"].([]any)
			if !ok || len(vis) != 1 || vis[0] != "app" {
				t.Errorf("步③ %s _meta.ui.visibility = %v, want [\"app\"]", tl.Name, ui["visibility"])
			}
		} else {
			modelCount++
			if tl.Meta != nil {
				t.Errorf("步③ 模型工具 %s 不应带 _meta: %+v", tl.Name, tl.Meta)
			}
		}
	}
	if modelCount != 4 || panelCount != 3 {
		t.Errorf("步③ 工具构成 = 模型%d/面板%d, want 4/3", modelCount, panelCount)
	}
	t.Logf("步③ PASS 四模型工具+三 app-only（_meta.ui.visibility=[\"app\"]）")

	// ── 步④~⑦ 模型四工具抽验（send→poll→ack→status，Phase 2 链路回归面）。──
	writeLine(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"aiteam_send",` +
		`"arguments":{"to_role":"executor","body":"panel-e2e"}}}`)
	resp = readRespC("步④send", "3")
	text := toolCallText(t, "步④send", resp, false)
	if !strings.Contains(text, "send OK seq=") {
		t.Errorf("步④ send 结果行 = %q, want 含 seq", text)
	}
	seq := regexp.MustCompile(`seq=(\d+)`).FindStringSubmatch(text)[1]

	writeLine(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"aiteam_poll","arguments":{}}}`)
	resp = readRespC("步⑤poll", "4")
	if text = toolCallText(t, "步⑤poll", resp, false); !strings.Contains(text, `"body":"panel-e2e"`) {
		t.Errorf("步⑤ poll = %q, want 含 panel-e2e", text)
	}

	writeLine(fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"aiteam_ack",`+
		`"arguments":{"seq":%s}}}`, seq))
	resp = readRespC("步⑥ack", "5")
	// M-60 T6：2xx 结果尾行带 identity=… 回显——业务面断言剥尾行。
	if text = toolCallText(t, "步⑥ack", resp, false); strings.SplitN(text, "\n", 2)[0] != "OK position="+seq {
		t.Errorf("步⑥ ack = %q, want OK position=%s", text, seq)
	}

	writeLine(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"aiteam_status","arguments":{}}}`)
	resp = readRespC("步⑦status", "6")
	if text = toolCallText(t, "步⑦status", resp, false); !strings.Contains(text, "generated_at") {
		t.Errorf("步⑦ status = %q, want 含 generated_at", text)
	}

	// ── 步⑧ app-only 抽验 aiteam_panel_board：恒启动身份快照成功。──
	writeLine(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"aiteam_panel_board","arguments":{}}}`)
	resp = readRespC("步⑧panel_board", "7")
	if text = toolCallText(t, "步⑧panel_board", resp, false); !strings.Contains(text, "generated_at") {
		t.Errorf("步⑧ panel_board = %q, want 含 generated_at", text)
	}

	// ── 步⑨ resources/list：面板资源三键契约值。──
	writeLine(`{"jsonrpc":"2.0","id":8,"method":"resources/list","params":{}}`)
	resp = readRespC("步⑨resources/list", "8")
	var listRes struct {
		Result struct {
			Resources []struct {
				URI      string `json:"uri"`
				Name     string `json:"name"`
				MimeType string `json:"mimeType"`
			} `json:"resources"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp["result"], &listRes.Result); err != nil {
		t.Fatalf("步⑨ result 解析失败: %v", err)
	}
	if len(listRes.Result.Resources) != 1 {
		t.Fatalf("步⑨ resources = %d, want 1", len(listRes.Result.Resources))
	}
	r0 := listRes.Result.Resources[0]
	if r0.URI != "ui://aiteam/panel.html" || r0.Name != "aiteam panel" ||
		r0.MimeType != "text/html;profile=mcp-app" {
		t.Errorf("步⑨ 资源 = %+v, want ui://aiteam/panel.html / aiteam panel / text/html;profile=mcp-app", r0)
	}
	t.Logf("步⑨ PASS resources/list 契约值")

	// ── 步⑩ resources/subscribe：空 result；基线落定窗后注入事件行。──
	writeLine(`{"jsonrpc":"2.0","id":9,"method":"resources/subscribe","params":{"uri":"ui://aiteam/panel.html"}}`)
	resp = readRespC("步⑩subscribe", "9")
	var subRes struct {
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(resp["result"], &subRes.Result); err != nil {
		t.Fatalf("步⑩ result 解析失败: %v", err)
	}
	if len(subRes.Result) != 0 {
		t.Errorf("步⑩ subscribe result = %v, want 空对象", subRes.Result)
	}
	time.Sleep(500 * time.Millisecond) // 基线=订阅时刻状态（异步基线落定窗覆盖）
	f, err := os.OpenFile(evPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("步⑪ 打开事件文件失败: %v", err)
	}
	if _, err := f.WriteString(`{"ts":"T002","tool":"Edit","summary":"面板注入"}` + "\n"); err != nil {
		t.Fatalf("步⑪ 注入事件失败: %v", err)
	}
	_ = f.Close()
	t.Logf("步⑪ 事件已注入（等轮询 diff 推送）")

	// ── 步⑪ 收 notifications/resources/updated（≤3s≈30 拍裕量，窄门短拍）。──
	deadline := time.Now().Add(3 * time.Second)
	gotNote := false
	for time.Now().Before(deadline) && !gotNote {
		line, ok := readLineC("步⑪通知", time.Until(deadline))
		if !ok {
			break
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if m["method"] != "notifications/resources/updated" {
			t.Logf("步⑪ 途中行（非通知）: %s", strings.TrimSpace(line))
			continue
		}
		params, _ := m["params"].(map[string]any)
		if params["uri"] != "ui://aiteam/panel.html" {
			t.Errorf("步⑪ 通知 uri = %v, want ui://aiteam/panel.html", params["uri"])
		}
		gotNote = true
		t.Logf("步⑪ PASS notifications/resources/updated 收到: %s", strings.TrimSpace(line))
	}
	if !gotNote {
		t.Fatalf("步⑪ 15s 窗口零推送（events diff 推送失灵；diag: %q）", diag.String())
	}

	// ── 步⑫ resources/read：mimeType 契约+内容=embed 源全文。──
	writeLine(`{"jsonrpc":"2.0","id":10,"method":"resources/read","params":{"uri":"ui://aiteam/panel.html"}}`)
	resp = readRespC("步⑫resources/read", "10")
	var readRes struct {
		Result struct {
			Contents []struct {
				URI      string `json:"uri"`
				MimeType string `json:"mimeType"`
				Text     string `json:"text"`
			} `json:"contents"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp["result"], &readRes.Result); err != nil {
		t.Fatalf("步⑫ result 解析失败: %v", err)
	}
	if len(readRes.Result.Contents) != 1 {
		t.Fatalf("步⑫ contents = %d, want 1", len(readRes.Result.Contents))
	}
	c0 := readRes.Result.Contents[0]
	if c0.MimeType != "text/html;profile=mcp-app" {
		t.Errorf("步⑫ mimeType = %q, want text/html;profile=mcp-app", c0.MimeType)
	}
	if c0.URI != "ui://aiteam/panel.html" {
		t.Errorf("步⑫ uri = %q, want ui://aiteam/panel.html", c0.URI)
	}
	if c0.Text == "" {
		t.Fatalf("步⑫ text 空, want embed 源全文")
	}
	wantHTML, err := assets.PluginPanelHTML()
	if err != nil {
		t.Fatalf("步⑫ 读 embed 源失败: %v", err)
	}
	if c0.Text != wantHTML {
		t.Errorf("步⑫ text ≠ embed 源（长度 got=%d want=%d）", len(c0.Text), len(wantHTML))
	}
	t.Logf("步⑫ PASS resources/read（mimeType=text/html;profile=mcp-app+embed 源 %d 字节）", len(c0.Text))

	// ── 步⑬ resources/unsubscribe：空 result+窗口期零新通知（退订停推送）。──
	writeLine(`{"jsonrpc":"2.0","id":11,"method":"resources/unsubscribe","params":{"uri":"ui://aiteam/panel.html"}}`)
	resp = readRespC("步⑬unsubscribe", "11")
	// 退订应答先于写=stopPoller 已 join。再注入一拍事件+1.5s 窗口断言零行
	// （若轮询未停，次拍必推；生产拍 5s——1.5s 窗内不覆盖次拍，改为 6s 窗保
	// 证跨过一个完整轮询拍）。
	f, err = os.OpenFile(evPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		_, _ = f.WriteString(`{"ts":"T003","tool":"Bash","summary":"退订后注入"}` + "\n")
		_ = f.Close()
	}
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		line, ok := readLineC("步⑬停推窗", time.Until(deadline))
		if !ok {
			break
		}
		t.Fatalf("步⑬ 退订后窗口出现意外行: %s", line)
	}
	t.Logf("步⑬ PASS unsubscribe 后 6s 窗口零行（退订停轮询，覆盖一整轮询拍）")

	// ── 步⑭ 收场：stdin EOF→退 0；stderr 安静面。──
	if err := inW.Close(); err != nil {
		t.Fatalf("关 stdin 失败: %v", err)
	}
	select {
	case code := <-codeCh:
		if code != 0 {
			t.Errorf("mcp 主环退出码 = %d, want 0", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("stdin EOF 后 mcp 主环 10s 未退")
	}
	if diag.String() != "" {
		t.Errorf("stderr 诊断 = %q, want 空（全链安静面）", diag.String())
	}
}
