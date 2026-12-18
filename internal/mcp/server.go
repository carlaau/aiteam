// Package mcp 实现 aiteam MCP server（v0.5.2 Phase 2/M-37 起，Phase 3/T2 资源
// 面扩展）：MCP stdio 传输的手写 JSON-RPC 2.0 最小协议面（零新依赖，仅
// stdlib+仓内既有包——SDK 路已被评估否决：依赖面不符单二进制哲学）。
//
// 传输口径（现行 MCP stdio 规范）：stdin 逐行一条 JSON-RPC 2.0 消息（UTF-8，
// \n 分隔，无 LSP Content-Length 帧）；Phase 3 起服务端有唯一主动推送面
// notifications/resources/updated（订阅后轮询 diff 命中，见 poller.go——与主环
// 并发写 stdout 走 writeMessage 互斥）；诊断走 stderr（stdio 是协议通道禁混写）。
//
// 方法面：initialize（回显客户端 protocolVersion；capabilities=tools+resources
// {subscribe:true}）/ ping（空 result 应答，P1-1——规范要求 MUST respond
// promptly with an empty response）/ notifications/initialized（通知，忽略）/
// tools/list（工具描述）/ tools/call（分发工具面，见 tools.go 与 paneltools.go）/
// resources/list|read|subscribe|unsubscribe（资源面，见 resources.go）。协议级
// 错误：未知方法=-32601 method not found，坏 params/未知工具或资源=-32602
// invalid params（MCP 规范：不存在的工具名归 invalid params）；其余 handler
// 异常兜底 -32603。畸形行：无法 JSON 解析=无法定位 id，忽略+stderr 一行诊断
// （规范允许，不回显原文防未知字节外泄）；JSON 可解析但无 id（或 id=null）=
// 通知，一律不响应（initialized 与未知通知同款）。
//
// 服务端主环：stdin 逐行读到 EOF/读失败/ctx 取消即收场退 0（收场 defer 停轮询
// ——goroutine 生命周期 EOF 口）；stderr 保持安静为主（畸形行诊断+轮询状态切
// 换诊断，无启动横幅）。本包协议层+资源面+轮询器（resources.go/poller.go），
// 业务面（模型可见四工具）同包 tools.go、面板 app-only 工具族 paneltools.go，
// 装配入口 internal/cli/mcp.go。
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

// 协议方法名（现行 MCP 规范面）与 JSON-RPC 保留错误码。
const (
	methodInitialize = "initialize"
	methodPing       = "ping"
	methodToolsList  = "tools/list"
	methodToolsCall  = "tools/call"

	codeMethodNotFound = -32601 // JSON-RPC：方法不存在
	codeInvalidParams  = -32602 // JSON-RPC：参数非法（含 MCP 未知工具）
	codeInternalError  = -32603 // JSON-RPC：内部错误（handler 契约外兜底）
)

// serverName initialize serverInfo.name 固定值（工具调用方据此识别本服务）。
const serverName = "aiteam"

// ─────────────────────────────────────────────────────────────────────────────
// JSON-RPC 2.0 线格式（手写最小面）
// ─────────────────────────────────────────────────────────────────────────────

// jsonrpcRequest 单条入站消息：ID 为 json.RawMessage 原样透传——JSON-RPC 的 id
// 允许 number/string，回显不解释不重排；缺键=nil，字面 null=畸形 id，两者均按
// 通知处理（不响应）。
type jsonrpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// rpcError JSON-RPC error 对象（code/message 两必备键；data 不用——错误详情
// 已并入 message，避免双通道表述分叉）。
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// jsonrpcResponse 出站消息：result 与 error 互斥（omitempty 互斥序列化——
// result 持非 nil 接口值恒出键，error 指针 nil 恒缺省）。
type jsonrpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// initializeParams initialize 参数面：本服务只消费 protocolVersion（回显用），
// capabilities/clientInfo 不消费（encoding/json 忽略未知键）。
type initializeParams struct {
	ProtocolVersion string `json:"protocolVersion"`
}

// initializeResult initialize 响应（§协议规范 1）：protocolVersion=回显客户端
// 请求版本；capabilities 声明 tools 面（{} 空对象=无子能力开关）；serverInfo
// 带仓内版本常量（ldflags 注入 server.Version 的运行时值）。
type initializeResult struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities"`
	ServerInfo      serverInfo     `json:"serverInfo"`
}

// serverInfo initialize 响应 serverInfo 段。
type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// toolsListResult tools/list 响应（§协议规范 3）：无分页游标（四工具恒全量）。
type toolsListResult struct {
	Tools []Tool `json:"tools"`
}

// toolCallParams tools/call 参数面：arguments 缺省按空参数表处理（JSON-RPC
// params 可省；四工具全部参数均有缺省语义或本地校验兜底）。_meta=宿主→server
// 方向的每请求窗凭据通道（M-60 Phase A，task-m60-bindings T3——宿主 mcpRequestMeta
// 恒下发 session_id+runtime_scope，审查 P0-1 实锤；畸形 _meta 不拒请求：解析
// 失败按无 _meta 处理，身份解析链落后续态）。
type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments map[string]any  `json:"arguments"`
	Meta      json.RawMessage `json:"_meta"`
}

// callMeta _meta 窗凭据解析产物（task-m60-bindings T3）：SessionID=宿主会话 id
// （主会话 sess_<uuid> 41 位/子代理 sess_subagent 前缀 56 位——形态校验在消费侧
// store.ValidateHostSessionID）；RuntimeScope=main|subagent（写入权双闸②辅助
// 判别，审查 P1-2）。
type callMeta struct {
	SessionID    string `json:"session_id"`
	RuntimeScope string `json:"runtime_scope"`
}

// ctxKeyCallMeta _meta 注入键（私有类型防跨包碰撞）——handleToolsCall 解析后经
// ctx 传给 handler：逐调用无状态（workspace 共享进程多窗安全，审查 P2-2），
// ToolHandler 签名零变。
type ctxKeyCallMeta struct{}

// callMetaFromCtx 取本调用 _meta 窗凭据；未注入（直调 handler 的单测等）返回零值。
func callMetaFromCtx(ctx context.Context) callMeta {
	m, _ := ctx.Value(ctxKeyCallMeta{}).(callMeta)
	return m
}

// toolCallResult tools/call 响应（§协议规范 4）：content 恒恰一个 text 段；
// isError=false 成功 / true 业务失败（serve 拒绝与不可达，文案沿用 CLI fail
// 链路，见 tools.go serveErrorResult）。
type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError"`
}

// toolContent tools/call content 元素（最小面：纯 text）。
type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ─────────────────────────────────────────────────────────────────────────────
// 服务端
// ─────────────────────────────────────────────────────────────────────────────

// Server MCP stdio 服务端：协议分发（本文件）+ 工具注册面（tools.go/
// paneltools.go）+ 资源面与订阅推送（resources.go/poller.go）。
// Phase 2 基线=零可变状态单循环无锁写 stdout；Phase 3 T2 转有状态——订阅集+
// 轮询 goroutine 句柄（mu 守卫）+stdout/stderr 写互斥（outMu/diagMu 守卫，
// 点2），后台轮询与主环并发面全部经锁收敛。
type Server struct {
	version  string
	tools    []Tool
	handlers map[string]ToolHandler

	// 资源面（WithPanelResource 装配；未装配=空列表+read 恒 -32602）。
	resources    []Resource
	readResource func(uri string) (string, bool)

	// 订阅推送面（WithChangePoller 装配；nil=无推送面，订阅只登记不轮询）。
	poller *ChangePoller

	// 有状态化可变面（mu 守卫；只被主环 goroutine 触达，锁为防御性收敛——
	// 测试断言面 pollRunning/pollDoneChan 从测试协程读，锁免竞态）：
	mu         sync.Mutex
	subs       map[string]bool // 订阅 uri 集（resources/subscribe 登记）
	serveCtx   context.Context // Serve 入环 ctx（轮询 ctx 的父）
	pollCancel context.CancelFunc
	pollDone   chan struct{} // 非 nil=轮询 goroutine 在跑（点3 句柄）

	// stdout/stderr 写互斥（点2）：后台轮询 goroutine 与主循环并发写，全部
	// 出站消息经 writeMessage（outMu）、诊断经 writeDiagLocked（diagMu）。
	outMu  sync.Mutex
	diagMu sync.Mutex
}

// ServerOption 服务端构造选项（Phase 3 T2 资源面装配）。
type ServerOption func(*Server)

// WithPanelResource 注册面板资源面：resources=list 恰此一项；read 命中 uri=
// content（embed 全文，cli 装配注入），未命中=-32602。
func WithPanelResource(res Resource, content string) ServerOption {
	return func(s *Server) {
		s.resources = []Resource{res}
		s.readResource = func(uri string) (string, bool) {
			if uri == res.URI {
				return content, true
			}
			return "", false
		}
	}
}

// WithChangePoller 装配订阅推送轮询器（订阅后起跑，见 poller.go）。
func WithChangePoller(p *ChangePoller) ServerOption {
	return func(s *Server) { s.poller = p }
}

// NewServer 构造服务端：version=仓内版本常量（initialize serverInfo 回显）；
// tools=工具描述面（tools/list 全量返回），其中 Handler 非 nil 者接线
// tools/call 分发，nil 视为未接线（调用按 MCP 规范归未知工具 -32602）；
// opts=资源面/轮询面装配（Phase 3 T2 起，缺省=Phase 2 形态等价：resources
// 空列表、无推送面）。
func NewServer(version string, tools []Tool, opts ...ServerOption) *Server {
	handlers := make(map[string]ToolHandler, len(tools))
	for _, t := range tools {
		if t.Handler != nil {
			handlers[t.Name] = t.Handler
		}
	}
	s := &Server{
		version:   version,
		tools:     tools,
		handlers:  handlers,
		resources: []Resource{}, // nil 不得序列化为 null（空面=空数组契约）
		subs:      map[string]bool{},
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Serve stdio 主环：逐行读 in，每行一条 JSON-RPC 消息独立处理；响应写 out，
// 诊断写 diag（运行时=stderr）。EOF/读失败/ctx 取消一律收场退 0——stdio 通道
// 关闭是 MCP 客户端的正常收场动作，服务端不发退出消息；收场 defer 停轮询
// （goroutine 生命周期 EOF 收场口，点3）。入环先存 ctx（订阅起轮询的父 ctx）
// 并绑定轮询出口（emit=锁内写 out；diag=锁内写 diag——点2）。行长度无上限
// （bufio.Reader.ReadString 累积读——tools/call 携带 ≤256KB 正文不会撞
// bufio.Scanner 默认 64KB 上限）。
func (s *Server) Serve(ctx context.Context, in io.Reader, out, diag io.Writer) int {
	s.mu.Lock()
	s.serveCtx = ctx
	s.mu.Unlock()
	if s.poller != nil {
		s.poller.bind(
			func(uri string) { s.writeNotification(out, uri) },
			func(format string, a ...any) {
				s.writeDiagLocked(diag, "aiteam mcp: "+format+"\n", a...)
			},
		)
	}
	defer func() {
		s.mu.Lock()
		s.stopPollerLocked()
		s.mu.Unlock()
	}()
	r := bufio.NewReader(in)
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			s.handleLine(ctx, []byte(line), out, diag)
		}
		if err != nil {
			return 0 // EOF（含末行无换行的残行已处理）与读失败同口径收场
		}
		if ctx.Err() != nil {
			return 0
		}
	}
}

// handleLine 单行分发（§协议规范 4~6 三分流）：空白行静默跳过（非协议消息，
// 不产生诊断噪声）；坏 JSON=畸形行（忽略+一行诊断）；无 id/id=null=通知（忽略）；
// 其余按 method 分发，未知方法 -32601。
func (s *Server) handleLine(ctx context.Context, line []byte, out, diag io.Writer) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	var req jsonrpcRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		s.writeDiagLocked(diag, "aiteam mcp: 忽略无法解析的入站行: %v\n", err)
		return
	}
	if len(req.ID) == 0 || bytes.Equal(bytes.TrimSpace(req.ID), []byte("null")) {
		return // 通知（notifications/initialized 与未知通知同款）：不响应不报错
	}
	switch req.Method {
	case methodInitialize:
		s.handleInitialize(out, &req)
	case methodPing:
		// P1-1（审查修复单）：MCP 规范（现行两版同文）ping「MUST respond promptly
		// with an empty response」——result 恰空对象（struct{} 序列化 {}）。缺失时
		// 按字面校验的宿主会判连接 stale 反复重启进程。
		s.writeResult(out, req.ID, struct{}{})
	case methodToolsList:
		s.writeResult(out, req.ID, toolsListResult{Tools: s.tools})
	case methodToolsCall:
		s.handleToolsCall(ctx, out, &req)
	case methodResourcesList:
		s.writeResult(out, req.ID, resourcesListResult{Resources: s.resources})
	case methodResourcesRead:
		s.handleResourcesRead(out, &req)
	case methodResourcesSubscribe:
		s.handleResourcesSubscribe(out, &req)
	case methodResourcesUnsubscribe:
		s.handleResourcesUnsubscribe(out, &req)
	default:
		s.writeError(out, req.ID, codeMethodNotFound, "method not found")
	}
}

// handleInitialize 握手①：盲回显客户端 protocolVersion（不协商不裁剪——盲回显
// =本实现能力面（三方法四工具）跨已知 MCP 版本语义稳定，可安全兼容任意客户端
// 声明版本；P3-4 审查修复单补记）。params 缺失/不可解析/缺 protocolVersion =
// -32602（坏 params 归协议级错误）。
func (s *Server) handleInitialize(out io.Writer, req *jsonrpcRequest) {
	var p initializeParams
	if len(req.Params) == 0 || json.Unmarshal(req.Params, &p) != nil ||
		strings.TrimSpace(p.ProtocolVersion) == "" {
		s.writeError(out, req.ID, codeInvalidParams, "invalid params: initialize 缺 protocolVersion")
		return
	}
	s.writeResult(out, req.ID, initializeResult{
		ProtocolVersion: p.ProtocolVersion,
		// Phase 3 T2：capabilities 增 resources{subscribe:true}（订阅能力声明——
		// 缺此声明宿主订阅即抛 McpResourceSubscribeUnsupportedError，探证 §一.2）。
		Capabilities: map[string]any{
			"tools":     map[string]any{},
			"resources": map[string]any{"subscribe": true},
		},
		ServerInfo: serverInfo{Name: serverName, Version: s.version},
	})
}

// handleToolsCall 握手④：工具分发。params 解析失败/工具未接线 = -32602（MCP
// 规范：不存在的工具名归 invalid params）；handler 返回的 invalidParamsError
// （工具参数本地校验，同 CLI 本地校验缺漏不发请求哲学）同码透传详情；其余
// handler 契约外错误兜底 -32603。业务面失败（serve 拒绝/不可达）不是协议错误
// ——handler 以 isError:true 结果返回（见 tools.go）。
func (s *Server) handleToolsCall(ctx context.Context, out io.Writer, req *jsonrpcRequest) {
	var p toolCallParams
	if len(req.Params) == 0 || json.Unmarshal(req.Params, &p) != nil {
		s.writeError(out, req.ID, codeInvalidParams, "invalid params: tools/call 参数解析失败")
		return
	}
	h, ok := s.handlers[p.Name]
	if !ok {
		s.writeError(out, req.ID, codeInvalidParams, "invalid params: 未知工具 "+p.Name)
		return
	}
	// _meta 窗凭据注入（M-60 T3）：解析失败（畸形 _meta）按无 _meta 处理——身份
	// 解析链落后续态，不因元数据畸形拒业务请求。
	var meta callMeta
	if len(p.Meta) > 0 {
		_ = json.Unmarshal(p.Meta, &meta) // 畸形→零值=无窗凭据
	}
	meta.SessionID = strings.TrimSpace(meta.SessionID)
	ctx = context.WithValue(ctx, ctxKeyCallMeta{}, meta)
	args := p.Arguments
	if args == nil {
		args = map[string]any{}
	}
	text, isError, err := h(ctx, args)
	if err != nil {
		var ip *invalidParamsError
		if errors.As(err, &ip) {
			s.writeError(out, req.ID, codeInvalidParams, "invalid params: "+ip.Error())
			return
		}
		s.writeError(out, req.ID, codeInternalError, "internal error: "+err.Error())
		return
	}
	s.writeResult(out, req.ID, toolCallResult{
		Content: []toolContent{{Type: "text", Text: text}},
		IsError: isError,
	})
}

// ─────────────────────────────────────────────────────────────────────────────
// 出站写面（stdout 是协议通道：只写响应/通知行，异常走 diag 不混写）
// ─────────────────────────────────────────────────────────────────────────────

// writeResult 成功响应：id 原样回显。
func (s *Server) writeResult(out io.Writer, id json.RawMessage, result any) {
	s.writeMessage(out, jsonrpcResponse{JSONRPC: "2.0", ID: id, Result: result})
}

// writeError 协议级错误响应（-32601/-32602/-32603）。
func (s *Server) writeError(out io.Writer, id json.RawMessage, code int, msg string) {
	s.writeMessage(out, jsonrpcResponse{
		JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg},
	})
}

// writeMessage 单条出站消息（响应/通知）序列化写 out（行式 JSON+\n），outMu
// 互斥（点2：后台轮询 goroutine 与主循环并发写 stdout——每条消息恰一次 Write
// 恰一整行）。marshal 失败防御性静默丢弃：响应字段均为固定可序列化类型，此
// 分支实际不可达；协议通道宁缺毋滥——半行比缺行更有害。
func (s *Server) writeMessage(out io.Writer, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_, _ = out.Write(append(b, '\n'))
}

// writeDiagLocked 诊断写 diag（stderr）加 diagMu——轮询 goroutine 状态切换诊断
// 与主循环畸形行诊断并发面互斥（stderr 是诊断通道，锁只保行完整性）。
func (s *Server) writeDiagLocked(diag io.Writer, format string, a ...any) {
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	fmt.Fprintf(diag, format, a...)
}
