package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"aiteam/internal/client"
	"aiteam/internal/store"
	"aiteam/internal/types"
)

// 本文件为四工具面（v0.5.2 Phase 2 T2，协议无关业务层）：aiteam_send/poll/
// ack/status 四工具的描述符（tools/list 契约文本）与 handler，走
// internal/client 复用与 CLI 同源零新链路（请求构造/响应解包/错误文案均对齐
// internal/cli/send.go、poll.go、ack.go、status.go 既有实现）。
//
// 身份默认值机制（§任务书四工具口径）：ToolDeps.Identity 携带 server 启动
// 身份四参（RunMCP 以 validateIdentity 全量校验保证完整），工具参数显式传
// （project/column/session/role 非空串）覆盖默认——mergeIdentity 单点合并。
//
// 错误层级口径（审查单 P2-3 修订，与实现逐字对齐）：
//   - 工具参数本地校验失败（缺必填/类型不符/枚举外/超限）→ invalidParamsError
//     → 协议级 -32602 invalid params（对齐 CLI 本地校验缺漏不发请求哲学，零网络）；
//   - serve 交互面全部错误——client.APIError（服务端拒绝）、client.UnreachableError
//     （不可达）与普通 error（响应超限/响应解析失败等）——handler 一律经
//     serveErrorResult 转 toolCallResult isError:true + text=Error() 原文（CLI
//     fail 链路同源文案，CLI 层仅补 "ERROR: " stderr 前缀）；client.Do 返回的
//     错误不进协议级 error 通道；
//   - 协议级 -32603 仅 handler 契约外异常兜底（server.go handleToolsCall）——
//     正常链路四 handler 的 Do 错误全走 serveErrorResult，实际不可达。

// Tool MCP 工具描述（tools/list 元素，§协议规范 3）：name/description/
// inputSchema 为 wire 基面；Meta（JSON 键 _meta）承载工具级元数据——Phase 3
// T2 起 app-only 面板工具带 {"ui":{"visibility":["app"]}}（宿主按可见性过滤，
// 不进模型上下文，探证 §三.3），模型可见工具 Meta=nil（键缺席）；Handler 不
// 序列化（json:"-"），nil=未接线（tools/call 按 MCP 规范归未知工具 -32602）。
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Meta        map[string]any `json:"_meta,omitempty"`
	Handler     ToolHandler    `json:"-"`
}

// ToolDeps 工具执行依赖：client + 启动默认身份四参 + 事件文件定位（Phase 3
// T2②起；server.go 协议层不感知业务依赖，测试可注入 httptest 地址的 client）。
// T1 骨架期 Client 可为零值。
type ToolDeps struct {
	Client     *client.Client
	Identity   client.Identity // 启动默认身份（validateIdentity 归一化产物）
	EventsFile string          // --events-file 显式路径（空=ResolveEventsFile cwd 回落链）
}

// ToolHandler 工具执行体签名：返回 (text, isError, err)。
//   - err=nil：text 为结果文本，isError 标注业务成败（isError=true 时 text=
//     错误文案，调用模型可读）；
//   - err=*invalidParamsError：协议层转 -32602（参数面本地校验失败）；
//   - err=其他：协议层兜底 -32603（handler 契约外，正常链路不产生）。
type ToolHandler func(ctx context.Context, args map[string]any) (text string, isError bool, err error)

// invalidParamsError 工具参数面本地校验失败（server.go 转 -32602，不发网络请求）。
type invalidParamsError struct{ msg string }

func (e *invalidParamsError) Error() string { return e.msg }

// invalidParams 构造参数校验错误（format 风格对齐 fmt.Errorf 惯例）。
func invalidParams(format string, a ...any) *invalidParamsError {
	return &invalidParamsError{msg: fmt.Sprintf(format, a...)}
}

// BuildTools 四工具装配：描述符（tools/list 契约文本）+ handler 接线。四工具
// 与 CLI 命令同源映射：aiteam_send→send --to-role（direct 单形态）、
// aiteam_poll→poll --json、aiteam_ack→ack --seq、aiteam_status→status --json。
func BuildTools(deps *ToolDeps) []Tool {
	return []Tool{
		{
			Name:        "aiteam_send",
			Description: "发送 direct 定向消息到目标角色信箱（等价 aiteam send --to-role）。to_role 必填；to_column 缺省=发送方栏目同栏；level 缺省 normal；body 必填 ≤256KB。身份四参 project/column/session/role 缺省用 server 启动默认，显式传覆盖。不写本地镜像文件（等价 --no-mirror）。返回 send OK seq=<N> 落格=<项目/栏目/角色>。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project":   strProp("项目 code（身份，缺省=server 启动默认）"),
					"column":    strProp("栏目 code（身份声明兼投递落点，缺省=server 启动默认）"),
					"session":   strProp("会话名（身份，缺省=server 启动默认）"),
					"role":      strProp("角色（发送方身份，缺省=server 启动默认）"),
					"to_role":   strProp("定向目标角色（必填）"),
					"to_column": strProp("目标栏目 code（缺省=发送方栏目同栏）"),
					"body":      strProp("正文 ≤256KB"),
					"level": map[string]any{
						"type":        "string",
						"enum":        []string{store.MessageLevelNormal, store.MessageLevelImportant, store.MessageLevelBlock},
						"description": "消息分级（缺省 normal）",
					},
				},
				"required": []string{"to_role", "body"},
			},
			Handler: deps.handleSend,
		},
		{
			Name:        "aiteam_poll",
			Description: "拉取信箱与对话消息（等价 aiteam poll --json）。信箱=column+role、对话=session 同拉，GET 幂等零位点推进；limit 缺省 500、0=显式全量。身份四参缺省用 server 启动默认，显式传覆盖。返回与 #10 响应同构 JSON：{mailbox_position, dialog_position, messages:[{seq,kind,level,body,sender,created_at}], cross_grid_hint}。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project": strProp("项目 code（身份，缺省=server 启动默认）"),
					"column":  strProp("栏目 code（信箱域，缺省=server 启动默认）"),
					"session": strProp("会话名（对话域，缺省=server 启动默认）"),
					"role":    strProp("角色（信箱域，缺省=server 启动默认）"),
					"limit": map[string]any{
						"type":        "integer",
						"minimum":     0,
						"description": "单次拉取上限（缺省 500，0=显式全量）",
					},
				},
			},
			Handler: deps.handlePoll,
		},
		{
			Name:        "aiteam_ack",
			Description: "推进信箱消费位点（等价 aiteam ack --seq <n>）。seq 必填（正整数）；位点归 column+role。身份四参缺省用 server 启动默认，显式传覆盖。返回 OK position=<信箱位点>。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project": strProp("项目 code（身份，缺省=server 启动默认）"),
					"column":  strProp("栏目 code（位点域，缺省=server 启动默认）"),
					"session": strProp("会话名（对话位点域，缺省=server 启动默认）"),
					"role":    strProp("角色（位点域，缺省=server 启动默认）"),
					"seq": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"description": "推进到该序号（必填；可先 aiteam_poll 取 messages 最大 seq）",
					},
				},
				"required": []string{"seq"},
			},
			Handler: deps.handleAck,
		},
		{
			Name:        "aiteam_status",
			Description: "观测单栏目板上态（等价 aiteam status --json）：信箱 pending/位点/哨兵活性、block 未回执清单。project/column 可显式覆盖定位域（缺省=server 启动默认）——注意身份四头随之变化，改它们=把自己注册/刷心跳进目标栏（身份声明兼投递落点，跨栏观测请起独立 MCP 实例）。返回与 #17 响应同构 JSON。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project": strProp("项目 code（定位域，缺省=server 启动默认）"),
					"column":  strProp("栏目 code（定位域，缺省=server 启动默认）"),
				},
			},
			Handler: deps.handleStatus,
		},
	}
}

// strProp 字符串参数描述（schema 简写）。
func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

// ─────────────────────────────────────────────────────────────────────────────
// 参数读取与身份合并（四 handler 共用）
// ─────────────────────────────────────────────────────────────────────────────

// argString 取字符串参数：TrimSpace 清洗后非空才算显式传（空串视同未传，落
// 启动默认——与 CLI validateIdentity 的清洗口径同源）。返回 (清洗值, 是否显式传)。
func argString(args map[string]any, key string) (string, bool) {
	v, ok := args[key].(string)
	if !ok {
		return "", false
	}
	v = strings.TrimSpace(v)
	return v, v != ""
}

// argInt64 取整数参数（JSON number → int64；encoding/json 对 map[string]any
// 的数字统一解为 float64，超 int64 精度域拒绝）。缺键/JSON null 返回 (0, nil)
// =未传；非数字/浮点小数/越界=参数错误。
func argInt64(args map[string]any, key string) (int64, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return 0, nil
	}
	n, ok := v.(float64)
	if !ok {
		return 0, fmt.Errorf("参数 %s 须为整数", key)
	}
	if n != float64(int64(n)) {
		return 0, fmt.Errorf("参数 %s 超出整数范围或含小数", key)
	}
	return int64(n), nil
}

// mergeIdentity 身份四参合并：工具参数显式传优先，缺省落启动默认（§任务书
// 身份默认值机制单点）。RunMCP 已保证默认身份完整，合并结果恒四参齐全。
func (d *ToolDeps) mergeIdentity(args map[string]any) client.Identity {
	id := d.Identity
	if v, ok := argString(args, "project"); ok {
		id.Project = v
	}
	if v, ok := argString(args, "column"); ok {
		id.Column = v
	}
	if v, ok := argString(args, "session"); ok {
		id.Session = v
	}
	if v, ok := argString(args, "role"); ok {
		id.Role = v
	}
	return id
}

// IdentityComplete 判身份四参齐全（导出面——cli 装配分支消费：齐备才装配
// ChangePoller 推送面；面板降级判定在 BuildPanelTools 内同源）。
func IdentityComplete(id client.Identity) bool { return identityComplete(id) }

// identityComplete 判身份四参齐全（TrimSpace 清洗口径与 validateIdentity 同源）。
func identityComplete(id client.Identity) bool {
	return strings.TrimSpace(id.Project) != "" && strings.TrimSpace(id.Column) != "" &&
		strings.TrimSpace(id.Session) != "" && strings.TrimSpace(id.Role) != ""
}

// resolveCallIdentity 四态身份解析链（M-60 Phase A，task-m60-bindings T3——A 案）：
//
//	态1 显式 arguments：身份四参全显式→ident=args 四参+凭据头=meta.SessionID
//	  （serve 声明绑定生效面——成功一次即自动绑定）；meta 缺省=纯显式（现状形态）。
//	态2 _meta 绑定解析：零显式+_meta.session_id 在→**两跳解析**（见 resolveBound
//	  Identity）：hop1 凭据头-only 读端点（零身份头）→serve 绑定表解析→2xx 回显
//	  双头取绑定身份；未命中 404 binding_not_found 透传（不回落默认——「换了个
//	  默认」禁，审查 P2-4）；hop2 以解析身份纯显式发业务请求（零凭据头=零绑定
//	  写入零竞态——serve 端 poll/ack query 必填 column/role 与 send target 缺省
//	  皆身份的函数，凭据头-only 单跳到业务端点会 400，两跳是零 handler 改动的
//	  唯一合规形态）；子代理 id/字面量照发 hop1（serve 拒落表仅请求级解析，
//	  教学句 T2 形态分叉）。
//	态3 启动默认回落：零显式+无 _meta（或部分显式+默认补齐=逐参合并现状兼容）
//	  →ident=默认/合并+零凭据头（回落请求不携带凭据头、不触发绑定写入——防
//	  单份默认身份污染绑定表，P1-1 内解）。
//	态4 硬错：身份不齐全（零显式+无 _meta+无默认 / 部分显式+无默认）→
//	  invalidParamsError（-32602，本地零网络）。
//
// 返回 (ident, hostID, source, ok, err)：hostID=业务请求凭据头值（态1=meta.SessionID
// 声明绑定生效面；态2/3 恒空——hop2 纯显式/回落态零绑定写入）；source∈
// {"declared","bound"}（T6 回显来源）；ok=false=态4 本地教学句或态2 hop1 失败
// （serve 404 透传，调用方 serveErrorResult）。
func (d *ToolDeps) resolveCallIdentity(ctx context.Context, args map[string]any) (client.Identity, string, string, bool, error) {
	meta := callMetaFromCtx(ctx)
	proj, hasProj := argString(args, "project")
	col, hasCol := argString(args, "column")
	sess, hasSess := argString(args, "session")
	role, hasRole := argString(args, "role")
	explicit := hasProj && hasCol && hasSess && hasRole // 四参全显式=显式态
	count := 0
	for _, ok := range []bool{hasProj, hasCol, hasSess, hasRole} {
		if ok {
			count++
		}
	}

	if explicit {
		// 态1：全显式——凭据头随 meta（缺省=空=纯显式现状形态），serve 声明态
		// 成功后绑定。source=declared（serve 回显头一致）。
		return client.Identity{Project: proj, Column: col, Session: sess, Role: role},
			meta.SessionID, "declared", true, nil
	}
	if count == 0 {
		if meta.SessionID != "" {
			// 态2：零显式+_meta→两跳绑定解析（身份判定权全归 serve 绑定表）。
			ident, err := d.resolveBoundIdentity(ctx, meta.SessionID)
			if err != nil {
				return client.Identity{}, "", "", false, err
			}
			return ident, "", "bound", true, nil
		}
		if identityComplete(d.Identity) {
			// 态3：零显式+无 _meta→启动默认回落（零凭据头，不触发绑定写入）。
			return d.Identity, "", "declared", true, nil
		}
		return client.Identity{}, "", "", false, invalidParams(
			"aiteam 四工具缺身份：无显式 project/column/session/role 参数、无 _meta 窗凭据、无 server 启动默认身份（aiteam mcp 未带身份四参启动）——首次调用请显式传身份四参（成功一次即自动绑定，此后全通道自动加载）")
	}
	// 部分显式（1~3 参）：
	if identityComplete(d.Identity) {
		// 态3 变体：逐参合并（现状行为零破坏）+零凭据头（合并身份掺默认——绑定
		// 写入防污染同口径）。
		return d.mergeIdentity(args), "", "declared", true, nil
	}
	return client.Identity{}, "", "", false, invalidParams(
		"aiteam 四工具身份参数部分缺失（显式 %d/4 参，无 server 启动默认身份可补齐）——请显式传全量身份四参 project/column/session/role，或以完整四参启动 aiteam mcp", count)
}

// resolveBoundIdentity 态2 两跳解析 hop1（task-m60-bindings T3）：GET /projects
// （非豁免读端点，恒 2xx 零副作用）+凭据头 only（零身份头）→serve identityBinding
// 绑定解析态→命中 2xx 回显双头取身份四元组；未命中 404 binding_not_found（含
// 子代理 id/字面量形态分叉教学句）原样透传。hop2（业务请求）由调用方以返回身份
// 纯显式发（零凭据头）。
func (d *ToolDeps) resolveBoundIdentity(ctx context.Context, hostID string) (client.Identity, error) {
	c := *d.Client // 浅拷贝（HTTP 底层共享，withIdentity 同款）
	c.Identity = client.Identity{}
	c.HostSession = hostID
	var raw json.RawMessage
	hdr, err := c.DoWithHeaders(ctx, http.MethodGet, "/api/v1/projects", nil, &raw)
	if err != nil {
		return client.Identity{}, err // 404 binding_not_found/不可达——透传
	}
	if hdr == nil {
		return client.Identity{}, fmt.Errorf("绑定解析回显缺失（serve 未回显身份头）——请显式传身份四参")
	}
	identStr := hdr.Get(types.HeaderAiteamIdentity)
	parts := strings.Split(identStr, "/")
	if len(parts) != 4 || strings.TrimSpace(identStr) == "" {
		return client.Identity{}, fmt.Errorf("绑定解析回显形态异常（%q ≠ <项目>/<栏目>/<会话>/<角色>）——请显式传身份四参", identStr)
	}
	return client.Identity{
		Project: parts[0], Column: parts[1], Session: parts[2], Role: parts[3],
	}, nil
}

// callClient 以解析产物派发请求客户端（态1：凭据头随 hostID 声明绑定；态2/3：
// hostID 恒空——hop2 纯显式/回落态零绑定写入）。
func (d *ToolDeps) callClient(ident client.Identity, hostID string) *client.Client {
	c := d.withIdentity(ident)
	c.HostSession = hostID
	return c
}

// identityEchoLine 回显尾行（M-60 Phase A T6 回显机械闸）：四工具 2xx 结果统一
// 追加 identity=<p>/<c>/<s>/<r> (bound|declared)——AI 每次可见「本次以谁身份执行」
// （回显不对即显式传纠正=重绑自愈）。来源判定：source=resolveCallIdentity 权威
// 产物（态1/3=declared；态2=bound——hop2 纯显式形态 serve 回显头恒 declared，
// 若取 hdr 会错标，故本地 source 优先）；hdr 回显双头仅在 source==declared 且
// serve 权威标注存在时采用（态1 声明态=serve 回显一致；态3 回落态无凭据头无
// 回显头=本地 declared 兜底）。
func identityEchoLine(hdr http.Header, ident client.Identity, source string) string {
	if source == "declared" && hdr != nil {
		if v := hdr.Get(types.HeaderAiteamIdentity); v != "" {
			return fmt.Sprintf("\nidentity=%s (%s)", v, hdr.Get(types.HeaderAiteamIdentitySource))
		}
	}
	return fmt.Sprintf("\nidentity=%s/%s/%s/%s (%s)",
		ident.Project, ident.Column, ident.Session, ident.Role, source)
}

// withIdentity 以合并身份派生请求客户端：浅拷贝 Client 结构只换 Identity 四头
// （HTTP 底层 *http.Client 指针共享，并发安全；不改动 ToolDeps.Client 本体，
// 保持依赖结构只读——身份默认值机制不产生跨调用状态残留）。
func (d *ToolDeps) withIdentity(ident client.Identity) *client.Client {
	c := *d.Client
	c.Identity = ident
	return &c
}

// ─────────────────────────────────────────────────────────────────────────────
// 响应镜像 DTO（client-side mirror 惯例：与 §2.2 端点同构，CLI 侧独立声明，
// 响应面变化时两侧同检；poll/status 纯透传面用 json.RawMessage 保字节同构）
// ─────────────────────────────────────────────────────────────────────────────

// sendMessageData 端点 #9 响应 data 镜像（§2.2 #9 恰四字段；与 cli.sendMessageData
// 同构镜像——MCP 只消费 seq 渲染结果行，其余键保留备 --json 语义对拍）。
type sendMessageData struct {
	Seq       int64  `json:"seq"`
	CreatedAt string `json:"created_at"`
	Level     string `json:"level"`
	Kind      string `json:"kind"`
}

// ackData 端点 #11 响应 data 镜像（§2.2 #11 恰双位点两键；与 cli.ackData 同构）。
type ackData struct {
	MailboxPosition int64 `json:"mailbox_position"`
	DialogPosition  int64 `json:"dialog_position"`
}

// send/poll 与 CLI 同源的两处常量（同值同源口径，服务端调整须同步）。
const (
	// maxSendBodyBytes 正文上限 256KB（§2.2 #9；与 cli/send.go maxSendBodyBytes 同值）。
	maxSendBodyBytes = 256 << 10
	// defaultPollLimit poll 缺省上限（D8 裁定：500 条分页，0=显式全量；
	// 与 cli/poll.go defaultPollLimit 同值）。
	defaultPollLimit = 500
)

// sendLevels level 白名单（store 常量同源，与 cli/send.go sendLevels 同口径）。
var sendLevels = []string{store.MessageLevelNormal, store.MessageLevelImportant, store.MessageLevelBlock}

// ─────────────────────────────────────────────────────────────────────────────
// 四工具 handler（成功面+参数本地校验+serve 错误映射）
// ─────────────────────────────────────────────────────────────────────────────

// serveErrorResult serve 调用失败 → isError:true 工具结果（T3 错误映射）：
// text=err.Error() 原文——APIError（服务端拒绝，机器码/状态码透传）与
// UnreachableError（不可达，「服务不可达 <原因>（server=<addr>）」§4.1 形状）
// 的 Error() 即 CLI fail 链路同源文案（cli.fail 仅补 "ERROR: " stderr 前缀，
// 文案本体由 client 层 Error() 产出），零本地拼接零新增脱敏面。业务失败不作
// 协议级 error 返回——单工具失败不中断 MCP 会话，调用模型可据文案自纠。
func serveErrorResult(err error) (string, bool, error) {
	return err.Error(), true, nil
}

// resolveFail 身份解析失败统一出口（task-m60-bindings T3）：invalidParamsError=
// 协议级 -32602（态4 本地校验，零网络）；其余（态2 hop1 的 serve 404 binding_
// not_found/不可达等业务拒绝）=isError:true 结果透传（serveErrorResult 语义
// ——serve 的业务拒绝不是 MCP 协议错误）。
func resolveFail(err error) (string, bool, error) {
	var ip *invalidParamsError
	if errors.As(err, &ip) {
		return "", false, err
	}
	return serveErrorResult(err)
}

// handleSend direct 定向发送（等价 cli send --to-role，§2.2 #9）：to_role 必填、
// body 非空且 ≤256KB、level 白名单（全部本地校验前置，零网络）；target.direct
// 的 column 缺省=发送方栏目同栏（M-43① 口径）。MCP 工具面不写本地镜像（等价
// --no-mirror——镜像双写属 CLI 本地文件职责，协议工具面不落调用方 CWD）；响应
// 缺权威 seq 防御与 cli/send.go 退 5 同哲学（消息可能已入库，如实标注）。
func (d *ToolDeps) handleSend(ctx context.Context, args map[string]any) (string, bool, error) {
	ident, hostID, source, ok, err := d.resolveCallIdentity(ctx, args)
	if !ok {
		return resolveFail(err)
	}
	toRole, ok := argString(args, "to_role")
	if !ok {
		return "", false, invalidParams("aiteam_send 缺必填参数 to_role（direct 定向目标角色）")
	}
	// body 原样透传（CLI 同款：仅 TrimSpace 判空，不清洗正文本身）。
	body, _ := args["body"].(string)
	if strings.TrimSpace(body) == "" {
		return "", false, invalidParams("aiteam_send 缺必填参数 body（正文非空，≤256KB）")
	}
	if len(body) > maxSendBodyBytes {
		return "", false, invalidParams("aiteam_send body 超过 256KB 上限")
	}
	level := store.MessageLevelNormal
	if v, ok := argString(args, "level"); ok {
		if !slices.Contains(sendLevels, v) {
			return "", false, invalidParams("aiteam_send level 须为 normal/important/block，得到 %q", v)
		}
		level = v
	}
	col := ident.Column
	if v, ok := argString(args, "to_column"); ok {
		col = v
	}
	if col == "" {
		// 绑定解析态（source=bound，ident 来自 serve 回显）下发送方栏目恒有值；
		// 此分支=身份面残缺的防御教学句（对齐 CLI 本地校验缺漏不发请求哲学）。
		return "", false, invalidParams("aiteam_send 缺目标栏目：发送方身份无栏目可用（绑定解析态异常）——请显式传 to_column")
	}
	payload := map[string]any{
		"target": map[string]any{
			"kind":   store.MessageKindDirect,
			"column": col,
			"role":   toRole,
		},
		"level": level,
		"body":  body,
	}
	var resp sendMessageData
	hdr, err := d.callClient(ident, hostID).DoWithHeaders(ctx, http.MethodPost, "/api/v1/messages", payload, &resp)
	if err != nil {
		return serveErrorResult(err)
	}
	// 服务端 201 但 data 残缺的防御（cli/send.go 同款）：seq 是结果行权威字段，
	// 缺失时不得静默输出 seq=0 误导（消息已入库无凭据可循）。
	if resp.Seq <= 0 {
		return "服务端响应缺权威字段（seq），消息可能已入库但无 seq 可循", true, nil
	}
	return fmt.Sprintf("send OK seq=%d 落格=%s/%s/%s%s",
		resp.Seq, ident.Project, col, toRole, identityEchoLine(hdr, ident, source)), false, nil
}

// handlePoll 信箱+对话拉取（等价 cli poll --json，§2.2 #10）：GET 幂等零位点
// 推进，query column/role/session=身份合并值+limit（缺省 500，0=显式全量，负值
// 本地拒）。响应 data 原样透传（json.RawMessage 保字节同构——与 CLI --json 输出
// 同构，零镜像 DTO 复刻）。
func (d *ToolDeps) handlePoll(ctx context.Context, args map[string]any) (string, bool, error) {
	ident, hostID, source, ok, err := d.resolveCallIdentity(ctx, args)
	if !ok {
		return resolveFail(err)
	}
	limit := int64(defaultPollLimit)
	if raw, present := args["limit"]; present && raw != nil {
		v, err := argInt64(args, "limit")
		if err != nil || v < 0 {
			return "", false, invalidParams("aiteam_poll limit 须为非负整数（缺省 500，0=显式全量）")
		}
		limit = v
	}
	q := url.Values{}
	q.Set("column", ident.Column)
	q.Set("role", ident.Role)
	q.Set("session", ident.Session)
	q.Set("limit", strconv.FormatInt(limit, 10))
	var raw json.RawMessage
	hdr, err := d.callClient(ident, hostID).DoWithHeaders(ctx, http.MethodGet, "/api/v1/mailbox?"+q.Encode(), nil, &raw)
	if err != nil {
		return serveErrorResult(err)
	}
	return string(raw) + identityEchoLine(hdr, ident, source), false, nil
}

// handleAck 位点推进（等价 cli ack --seq，§2.2 #11）：seq 必填正整数（MCP 面
// 不提供 CLI 的「省略=推进到各自最大可见」语义——调用方先 poll 取最大 seq），
// column/role/session/seq 全走 query（服务端 resolveMailboxDomain 同口径）。
func (d *ToolDeps) handleAck(ctx context.Context, args map[string]any) (string, bool, error) {
	ident, hostID, source, ok, err := d.resolveCallIdentity(ctx, args)
	if !ok {
		return resolveFail(err)
	}
	seq, err := argInt64(args, "seq")
	if err != nil || seq <= 0 {
		return "", false, invalidParams("aiteam_ack 缺必填参数 seq（正整数；可先 aiteam_poll 取 messages 最大 seq）")
	}
	q := url.Values{}
	q.Set("column", ident.Column)
	q.Set("role", ident.Role)
	q.Set("session", ident.Session)
	q.Set("seq", strconv.FormatInt(seq, 10))
	var pos ackData
	hdr, err := d.callClient(ident, hostID).DoWithHeaders(ctx, http.MethodPost, "/api/v1/acks?"+q.Encode(), nil, &pos)
	if err != nil {
		return serveErrorResult(err)
	}
	// 输出与 cli/ack.go 成功行同源形态（position 语境=信箱位点，§4.2 样例）+T6
	// 回显尾行（identity=<p>/<c>/<s>/<r> (bound|declared)）。
	return fmt.Sprintf("OK position=%d%s", pos.MailboxPosition, identityEchoLine(hdr, ident, source)), false, nil
}

// handleStatus 单栏目板上态（等价 cli status --json，§2.2 #17）：mode=column，
// 定位域=身份合并后的 project/column（一参两用同 CLI），身份四头经 client 注入
// （心跳中间件隐式注册+刷心跳）。响应 data 原样透传（含哨兵/位点/pending 全键）。
func (d *ToolDeps) handleStatus(ctx context.Context, args map[string]any) (string, bool, error) {
	ident, hostID, source, ok, err := d.resolveCallIdentity(ctx, args)
	if !ok {
		return resolveFail(err)
	}
	q := url.Values{}
	q.Set("mode", "column")
	q.Set("project", ident.Project)
	q.Set("column", ident.Column)
	var raw json.RawMessage
	hdr, err := d.callClient(ident, hostID).DoWithHeaders(ctx, http.MethodGet, "/api/v1/status?"+q.Encode(), nil, &raw)
	if err != nil {
		return serveErrorResult(err)
	}
	return string(raw) + identityEchoLine(hdr, ident, source), false, nil
}
