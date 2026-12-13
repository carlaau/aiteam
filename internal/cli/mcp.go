package cli

import (
	"context"
	"io"
	"os"

	"aiteam/internal/assets"
	"aiteam/internal/mcp"
	"aiteam/internal/server"
)

// mcp.go —— `aiteam mcp` 命令（v0.5.2 Phase 2/M-37，Phase 3/T2 资源面扩展）：
// stdio MCP server 装配与主环启动。本文件只做 flag→依赖组装：身份四参=工具调用
// 的缺省身份（validateIdentity 全量校验同 CLI 惯例——启动期缺参退 2 不起环）；
// server/token 走五级查找链（buildClient 同款）；协议面与工具面全在 internal/mcp。
// Phase 3 T2 起装配面板资源面（embed HTML 经 resources/read 吐出）+订阅推送轮询
// 器（serve 摘要 diff——面板数据面在 app-only 工具族，见 internal/mcp/paneltools.go）。
// stdout/stdin 是 MCP 协议通道，诊断走 stderr（diag 注入）；退出码恒 0
// （stdio 通道关闭即正常收场，运行错不发产物面——协议错误在响应行内表达）。

// RunMCP `aiteam mcp` 一级命令入口（main.go 分发）。
func RunMCP(args []string) int {
	return runMCP(context.Background(), args, "", os.Stdin, os.Stdout, os.Stderr)
}

// runMCP mcp 命令主链（serverOverride 供测试注入 httptest 地址，B1 命令同款；
// in/out/diag 注入供端到端测试——真实运行传 os 三件）。
func runMCP(ctx context.Context, args []string, serverOverride string, in io.Reader, out, diag io.Writer) int {
	fs := newFlagSet("aiteam mcp",
		"用法: aiteam mcp "+identityUsage+" [--server <地址>] [--token <令牌>] [--events-file <events.jsonl 路径>]（身份四参=工具调用的缺省身份；面板观测工具恒启动身份）")
	var id identityFlags
	var eventsFile string
	registerCommonFlags(fs, &id)
	fs.StringVar(&eventsFile, "events-file", "",
		"事件流文件路径（工作区 .aiteam/events.jsonl；缺省=进程 cwd 下探 .aiteam/events.jsonl，未命中=事件源未定位）")
	if proceed, exit := parseFlags(fs, args); !proceed {
		return exit
	}
	ident, err := validateIdentity(id)
	if err != nil {
		return fail(err)
	}
	c, err := buildClient(id, ident, serverOverride)
	if err != nil {
		return fail(err)
	}
	panelHTML, err := assets.PluginPanelHTML()
	if err != nil {
		return fail(err) // embed 编译期保证在位，此支防御性（装配错不静默吞）
	}
	deps := &mcp.ToolDeps{Client: c, Identity: ident, EventsFile: eventsFile}
	tools := mcp.BuildTools(deps)
	tools = append(tools, mcp.BuildPanelTools(deps)...) // 四模型工具+三 app-only 面板工具
	srv := mcp.NewServer(server.Version, tools,
		mcp.WithPanelResource(mcp.PanelResourceDescriptor(), panelHTML),
		mcp.WithChangePoller(mcp.NewChangePoller(deps)),
	)
	return srv.Serve(ctx, in, out, diag)
}
