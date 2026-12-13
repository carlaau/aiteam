package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bytes"

	"aiteam/internal/mcp"
)

// internal/cli/mcp 命令装配测试（v0.5.2 Phase 2 T2，TDD 先红后绿）：RunMCP
// 参数面（身份四参必填=工具调用缺省身份，缺参退 2 不起环）+ 端到端组装
// （flag→client→mcp.Server.Serve 注入 IO，真 serve 挂 httptest——与 B1 命令
// 同款 serverOverride 注入惯例）。

// TestRunMCPMissingIdentityUsageError 身份四参缺任一 = 用法错误退 2（CLI 惯例
// 同款，不起 stdio 主环不发网络请求；CLI 阶段错误走 fail()→os.Stderr，与协议
// 面 diag 注入通道分立——故 stderr 断言走 captureStdoutStderr 夹具）。
func TestRunMCPMissingIdentityUsageError(t *testing.T) {
	var out, diag bytes.Buffer
	var code int
	_, stderr := captureStdoutStderr(t, func() {
		code = runMCP(context.Background(), nil, "",
			strings.NewReader(""), &out, &diag)
	})
	if code != 2 {
		t.Errorf("退出码 = %d, want 2（缺身份退 2）", code)
	}
	if stderr == "" {
		t.Errorf("stderr 为空, want 用法提示")
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want 空（未起环）", out.String())
	}
}

// TestRunMCPUnknownFlagUsageError 未知 flag = 用法错误退 2（flag 包既有分流）。
func TestRunMCPUnknownFlagUsageError(t *testing.T) {
	var out, diag bytes.Buffer
	var code int
	captureStdoutStderr(t, func() {
		code = runMCP(context.Background(),
			append(integArgs(regAuthProject, regAuthColumn, "s", "r"), "--nope"), "",
			strings.NewReader(""), &out, &diag)
	})
	if code != 2 {
		t.Errorf("退出码 = %d, want 2（未知 flag）", code)
	}
}

// TestRunMCPEndToEnd 装配端到端：真 serve 挂 httptest（startRegTestServer
// 引导域夹具），stdin 注入握手+initialized+tools/call aiteam_status 三行——
// 断言 initialize 回显、通知零响应、status 结果经身份默认值机制透传成功
// （isError=false 且 text 含板上态 JSON 键）。
func TestRunMCPEndToEnd(t *testing.T) {
	addr := startRegTestServer(t)
	var out, diag bytes.Buffer
	args := integArgs(regAuthProject, regAuthColumn, "mcp-e2e", "controller")
	code := runMCP(context.Background(), args, addr,
		strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n"+
				`{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"+
				`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"aiteam_status","arguments":{}}}`+"\n"),
		&out, &diag)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0（stderr: %q）", code, diag.String())
	}
	lines := nonEmptyMCPLines(out.String())
	if len(lines) != 2 {
		t.Fatalf("响应行数 = %d, want 2（通知不产生响应行）", len(lines))
	}
	var initResp struct {
		ID     int64 `json:"id"`
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &initResp); err != nil {
		t.Fatalf("initialize 响应解析失败: %v", err)
	}
	if initResp.ID != 1 || initResp.Result.ProtocolVersion != "2025-06-18" {
		t.Errorf("initialize 响应 = %s, want id=1 且版本回显", lines[0])
	}
	if initResp.Result.ServerInfo.Name != "aiteam" || initResp.Result.ServerInfo.Version == "" {
		t.Errorf("serverInfo = %+v, want name=aiteam+仓内版本", initResp.Result.ServerInfo)
	}
	var callResp struct {
		ID     int64 `json:"id"`
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &callResp); err != nil {
		t.Fatalf("tools/call 响应解析失败: %v", err)
	}
	if callResp.ID != 2 || callResp.Result.IsError {
		t.Errorf("tools/call 响应 = %s, want id=2 且 isError=false", lines[1])
	}
	if len(callResp.Result.Content) != 1 || callResp.Result.Content[0].Type != "text" {
		t.Fatalf("content = %+v, want 单 text 段", callResp.Result.Content)
	}
	if !strings.Contains(callResp.Result.Content[0].Text, "generated_at") {
		t.Errorf("status text = %q, want 含板上态 JSON（generated_at 键）",
			callResp.Result.Content[0].Text)
	}
}

// TestRunMCPUnknownToolProtocolError 装配面：未知工具经 RunMCP 全链 = -32602
// （协议错误响应可从真实进程面观察到）。
func TestRunMCPUnknownToolProtocolError(t *testing.T) {
	addr := startRegTestServer(t)
	var out, diag bytes.Buffer
	code := runMCP(context.Background(),
		integArgs(regAuthProject, regAuthColumn, "mcp-e2e", "controller"), addr,
		strings.NewReader(
			`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"aiteam_watch","arguments":{}}}`+"\n"),
		&out, &diag)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0（stderr: %q）", code, diag.String())
	}
	var resp struct {
		ID    int64 `json:"id"`
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(nonEmptyMCPLines(out.String())[0]), &resp); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if resp.Error == nil || resp.Error.Code != -32602 {
		t.Errorf("error = %+v, want code -32602（未知工具）", resp.Error)
	}
}

// TestRunMCPEventsFileWiring --events-file flag 装配（v0.5.2 Phase 3 T2②）：
// 显式路径直读面——aiteam_panel_events 经 runMCP 全链返回文件事件行；缺省态
// （无 flag）cwd 下探未命中=「事件源未定位」降级 isError（回落链③口径；测试
// cwd=internal/cli 包目录，无 .aiteam/events.jsonl 运行时态）。
func TestRunMCPEventsFileWiring(t *testing.T) {
	addr := startRegTestServer(t)
	dir := t.TempDir()
	evPath := filepath.Join(dir, "events.jsonl")
	eventLine := `{"ts":"2026-12-13T10:00:00+08:00","project":"proj-a","column":"05",` +
		`"session":"s1","role":"executor","tool":"Edit","summary":"改了面板"}`
	if err := os.WriteFile(evPath, []byte(eventLine+"\n"), 0o644); err != nil {
		t.Fatalf("写事件文件失败: %v", err)
	}
	args := append(integArgs(regAuthProject, regAuthColumn, "mcp-ev", "executor"),
		"--events-file", evPath)
	var out, diag bytes.Buffer
	code := runMCP(context.Background(), args, addr,
		strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n"+
				`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"aiteam_panel_events","arguments":{}}}`+"\n"),
		&out, &diag)
	if code != 0 {
		t.Fatalf("退出码 = %d, want 0（stderr: %q）", code, diag.String())
	}
	lines := nonEmptyMCPLines(out.String())
	if len(lines) != 2 {
		t.Fatalf("响应行数 = %d, want 2", len(lines))
	}
	var callResp struct {
		ID     int64 `json:"id"`
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &callResp); err != nil {
		t.Fatalf("tools/call 响应解析失败: %v", err)
	}
	if callResp.ID != 2 || callResp.Result.IsError {
		t.Fatalf("aiteam_panel_events isError = %v, want false（text: %+v）",
			callResp.Result.IsError, callResp.Result.Content)
	}
	var events struct {
		Path   string `json:"path"`
		Total  int    `json:"total"`
		Events []struct {
			Ts      string `json:"ts"`
			Project string `json:"project"`
			Tool    string `json:"tool"`
			Summary string `json:"summary"`
		} `json:"events"`
	}
	if err := json.Unmarshal([]byte(callResp.Result.Content[0].Text), &events); err != nil {
		t.Fatalf("events text 非法 JSON: %v", err)
	}
	if events.Path != evPath || events.Total != 1 || len(events.Events) != 1 {
		t.Fatalf("events = path:%q total:%d n:%d, want 显式路径命中 1 行",
			events.Path, events.Total, len(events.Events))
	}
	if events.Events[0].Tool != "Edit" || events.Events[0].Summary != "改了面板" {
		t.Errorf("事件行 = %+v, want tool=Edit summary=改了面板", events.Events[0])
	}

	// 缺省态（无 --events-file）：cwd 下探未命中=降级 isError。
	var out2, diag2 bytes.Buffer
	code = runMCP(context.Background(), integArgs(regAuthProject, regAuthColumn, "mcp-ev2", "executor"), addr,
		strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n"+
				`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"aiteam_panel_events","arguments":{}}}`+"\n"),
		&out2, &diag2)
	if code != 0 {
		t.Fatalf("缺省态退出码 = %d, want 0（stderr: %q）", code, diag2.String())
	}
	var callResp2 struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(nonEmptyMCPLines(out2.String())[1]), &callResp2); err != nil {
		t.Fatalf("缺省态响应解析失败: %v", err)
	}
	if !callResp2.Result.IsError || !strings.Contains(callResp2.Result.Content[0].Text, "事件源未定位") {
		t.Errorf("缺省态 = isError:%v text:%q, want isError:true+事件源未定位（cwd 未命中降级）",
			callResp2.Result.IsError, callResp2.Result.Content[0].Text)
	}
}

// nonEmptyMCPLines 切出非空响应行（与 mcp 包测试同款助手；cli 侧独立声明）。
func nonEmptyMCPLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// mcp 包面回环自证：cli 装配使用的 mcp.BuildTools/NewServer 导出面编译期可见
// （防止装配面被误改签名）。
var _ = mcp.BuildTools
