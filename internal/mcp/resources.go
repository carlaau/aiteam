package mcp

import (
	"encoding/json"
	"io"
)

// resources.go —— MCP 资源面（v0.5.2 Phase 3 T2）：面板资源 list/read + 订阅/
// 退订登记。形态对齐 MCP 规范（现行版 resources 族）与 Phase 3 spec §2.1 时序：
// 面板 HTML 以 go:embed 编入二进制（internal/assets/plugin-panel），resources/
// read 由本进程吐出全文；subscribe/unsubscribe 登记 uri 订阅集，末个退订停轮询
// （poller.go——「无订阅者不起轮询」）。
//
// 未知资源 uri 归 -32602 invalid params（与未知工具同款 MCP 口径，Phase 2 实况
// 同源）；resources/unsubscribe 幂等（宿主页面销毁可能逐 uri 多次退订，重复退订
// 恒空 result 成功）。

// 协议方法名与通知名（MCP 规范 resources 族）。
const (
	methodResourcesList        = "resources/list"
	methodResourcesRead        = "resources/read"
	methodResourcesSubscribe   = "resources/subscribe"
	methodResourcesUnsubscribe = "resources/unsubscribe"

	notificationResourcesUpdated = "notifications/resources/updated"
)

// 面板资源三键契约值（spec §2.1/§1.2 ui.surfaces.resourceUri 同源——插件
// manifest 的 resourceUri 与此逐字一致才挂得上）。
const (
	panelResourceURI  = "ui://aiteam/panel.html"
	panelResourceName = "aiteam panel"
	// panelResourceMIME MCP App UI 面 mimeType（spec 契约字面，含 profile 参数）。
	panelResourceMIME = "text/html;profile=mcp-app"
)

// panelResourceDescription resources/list description 键文案。
const panelResourceDescription = "aiteam 桌面看板面板（MCP App UI 面）：板上态/信箱/事件流三分区+keeper 占位；数据经 app-only 工具族（aiteam_panel_*）拉取"

// Resource 资源描述符（resources/list 元素，§协议规范）。
type Resource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType"`
}

// PanelResourceDescriptor 面板资源描述符（cli 装配经 WithPanelResource 注入）。
func PanelResourceDescriptor() Resource {
	return Resource{
		URI:         panelResourceURI,
		Name:        panelResourceName,
		Description: panelResourceDescription,
		MimeType:    panelResourceMIME,
	}
}

// resourcesListResult resources/list 响应（无分页游标——单资源恒全量）。
type resourcesListResult struct {
	Resources []Resource `json:"resources"`
}

// resourceContent resources/read contents 元素（面板=纯 text 形态）。
type resourceContent struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
}

// resourcesReadResult resources/read 响应。
type resourcesReadResult struct {
	Contents []resourceContent `json:"contents"`
}

// uriParams resources/read/subscribe/unsubscribe 参数面（恰一 uri 键）。
type uriParams struct {
	URI string `json:"uri"`
}

// jsonrpcNotification 服务端主动通知线格式（无 id 键——JSON-RPC 2.0 通知形态；
// 与 jsonrpcResponse 分立声明：响应面 id 无 omitempty 恒回显，通知面 id 恒缺席）。
type jsonrpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// parseURIParams 解析 uri 参数面：params 缺失/不可解析/uri 空 = false（调用方
// 回 -32602）。
func parseURIParams(req *jsonrpcRequest) (string, bool) {
	var p uriParams
	if len(req.Params) == 0 || json.Unmarshal(req.Params, &p) != nil {
		return "", false
	}
	if p.URI == "" {
		return "", false
	}
	return p.URI, true
}

// findResource 按 uri 查已注册资源描述符（未装配/未命中 = nil）。
func (s *Server) findResource(uri string) *Resource {
	for i := range s.resources {
		if s.resources[i].URI == uri {
			return &s.resources[i]
		}
	}
	return nil
}

// handleResourcesRead resources/read：uri 命中面板 → contents 恰一 text 元素
// （readResource 装配闭包产出 embed 全文）；未知 uri → -32602。
func (s *Server) handleResourcesRead(out io.Writer, req *jsonrpcRequest) {
	uri, ok := parseURIParams(req)
	if !ok {
		s.writeError(out, req.ID, codeInvalidParams, "invalid params: resources/read 缺 uri")
		return
	}
	res := s.findResource(uri)
	if res == nil || s.readResource == nil {
		s.writeError(out, req.ID, codeInvalidParams, "invalid params: 资源不存在 "+uri)
		return
	}
	text, ok := s.readResource(uri)
	if !ok {
		s.writeError(out, req.ID, codeInvalidParams, "invalid params: 资源不存在 "+uri)
		return
	}
	s.writeMessage(out, jsonrpcResponse{
		JSONRPC: "2.0", ID: req.ID,
		Result: resourcesReadResult{Contents: []resourceContent{{
			URI: uri, MimeType: res.MimeType, Text: text,
		}}},
	})
}

// handleResourcesSubscribe resources/subscribe：登记订阅并起轮询（首个订阅=
// poller 启动口，见 poller.go 点3）；未知 uri → -32602（不存在的资源无从订阅）。
func (s *Server) handleResourcesSubscribe(out io.Writer, req *jsonrpcRequest) {
	uri, ok := parseURIParams(req)
	if !ok {
		s.writeError(out, req.ID, codeInvalidParams, "invalid params: resources/subscribe 缺 uri")
		return
	}
	if s.findResource(uri) == nil {
		s.writeError(out, req.ID, codeInvalidParams, "invalid params: 资源不存在 "+uri)
		return
	}
	s.mu.Lock()
	if s.subs == nil {
		s.subs = map[string]bool{}
	}
	s.subs[uri] = true
	s.startPollerLocked() // 点3 启动口：首个订阅起 goroutine（ctx=Serve 入环 ctx）
	s.mu.Unlock()
	s.writeMessage(out, jsonrpcResponse{JSONRPC: "2.0", ID: req.ID, Result: struct{}{}})
}

// handleResourcesUnsubscribe resources/unsubscribe：逐 uri 退订（宿主页面销毁
// 动线）；末个退订停轮询（点1——「无订阅者不起轮询」）。uri 校验与 subscribe
// 同面：不存在的资源=-32602；存在但未订阅=幂等空 result 成功（宿主可能逐 uri
// 多次退订）。
func (s *Server) handleResourcesUnsubscribe(out io.Writer, req *jsonrpcRequest) {
	uri, ok := parseURIParams(req)
	if !ok {
		s.writeError(out, req.ID, codeInvalidParams, "invalid params: resources/unsubscribe 缺 uri")
		return
	}
	if s.findResource(uri) == nil {
		s.writeError(out, req.ID, codeInvalidParams, "invalid params: 资源不存在 "+uri)
		return
	}
	s.mu.Lock()
	delete(s.subs, uri)
	if len(s.subs) == 0 {
		s.stopPollerLocked() // 点1：末个退订停轮询（cancel+join 后才应答）
	}
	s.mu.Unlock()
	s.writeMessage(out, jsonrpcResponse{JSONRPC: "2.0", ID: req.ID, Result: struct{}{}})
}

// writeNotification 推送 notifications/resources/updated（{uri}）到 stdout——
// 后台轮询 goroutine 与主循环共用出口，写互斥在 writeMessage（点2）。
func (s *Server) writeNotification(out io.Writer, uri string) {
	s.writeMessage(out, jsonrpcNotification{
		JSONRPC: "2.0",
		Method:  notificationResourcesUpdated,
		Params:  map[string]any{"uri": uri},
	})
}
