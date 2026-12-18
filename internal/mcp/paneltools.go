package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

// paneltools.go —— app-only 面板工具族（v0.5.2 Phase 3 T2②，spec §2.3）：三类
// 面板数据工具，tools/list 带 _meta.ui.visibility=["app"]（宿主按可见性过滤，
// 模型不可见；桌面面板经 callTool 调用，spec §3.2 window.zcode 别名路）。
//
//   aiteam_panel_board    板上态快照（serve HTTP——语义同 aiteam_status，定位域
//                         恒启动默认身份）；
//   aiteam_panel_mailbox  信箱统计（serve HTTP——poll 语义只读版：pending 计数+
//                         最近未读摘要）；
//   aiteam_panel_events   事件流窗口（本地 events.jsonl 同机直读——尾窗 N 行+
//                         分页，窗口化规避 8MiB 资源读限额与 64KiB
//                         structuredContent 限额，spec §3.3）。
//
// 点5 锁面（身份副作用口径，spec §2.2-5）：三工具一律拒绝 project/column/
// session/role 覆盖参数（rejectIdentityOverride → -32602）——serve 心跳中间件
// 对每个带身份头的请求刷会话 last_seen_at（轮询/面板调用同此副作用），观测域
// 覆盖=把心跳刷进他栏（跨栏副作用），面板观测面锁死启动身份（Phase 2 P2-2
// 「显式覆盖+教学警示」的锁死版：面板无模型自纠能力，直接拒绝为唯一安全面）。
//
// serve 不可达降级口径（spec §2.2-4/§3.1）：board/mailbox 走 serveErrorResult
// （isError:true+CLI fail 链路同源文案）——面板据此渲染「serve 不可达」降级态
// （区A/区B），事件区（本地直读）不受影响。

// 工具名（spec §2.3 建议名落定）。
const (
	panelToolBoard   = "aiteam_panel_board"
	panelToolMailbox = "aiteam_panel_mailbox"
	panelToolEvents  = "aiteam_panel_events"
)

// 面板观测面参数上界（64KiB structuredContent 限额对策，spec §3.3）。
const (
	eventsDefaultLimit  = 100  // 事件尾窗缺省行数
	eventsMaxLimit      = 1000 // 事件尾窗上限行数
	mailboxHeadMax      = 20   // 最近未读摘要条数上限
	mailboxBodyMaxRunes = 200  // 未读摘要单条正文 rune 截断
)

// appOnlyMeta app-only 工具 _meta（宿主面板可见、模型不可见）。
func appOnlyMeta() map[string]any {
	return map[string]any{
		"ui": map[string]any{"visibility": []string{"app"}},
	}
}

// BuildPanelTools 三面板工具装配（cli 装配接在 BuildTools 之后——tools/list=
// 四模型工具+三 app-only 工具全量，宿主过滤面在宿主侧）。M-60 Phase B T2
// （task-m60-phaseb）：Phase A 降级教学句包装撤除——面板三工具自解析链接管
// （宿主 call_tool 恒下发 _meta〔P0-1 实锤，app-only 同通道〕）：board 走
// handleStatus 四态解析链、mailbox 走 resolveCallIdentity、events 本地直读零
// 身份——裸形态（manifest 四参退役后）面板数据链不断（绑定解析可用面）。
func BuildPanelTools(deps *ToolDeps) []Tool {
	return panelToolDefs(deps)
}

// panelToolDefs 三面板工具定义本体（装配原貌）。
func panelToolDefs(deps *ToolDeps) []Tool {
	return []Tool{
		{
			Name: panelToolBoard,
			Meta: appOnlyMeta(),
			Description: "桌面面板专用（app-only，模型不可见）：板上态快照（等价 aiteam_status --json，" +
				"mode=column）。定位域恒启动身份（server 启动默认），不接受 project/column/session/role 覆盖" +
				"（身份头每请求刷会话心跳，覆盖=把心跳刷进他栏——面板观测面锁死启动身份）。" +
				"serve 不可达时 isError=true 返回不可达文案=面板板上态区降级依据。返回与 #17 响应同构 JSON。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Handler: deps.handlePanelBoard,
		},
		{
			Name: panelToolMailbox,
			Meta: appOnlyMeta(),
			Description: "桌面面板专用（app-only，模型不可见）：信箱统计（poll 语义只读版）——pending 计数" +
				"（拉取窗内 seq>信箱位点的待消费数）+最近未读摘要（最新在前，≤20 条，单条正文截 200 字符）。" +
				"信箱域恒启动身份（server 启动默认），不接受 project/column/session/role 覆盖（同板上态锁面）。" +
				"serve 不可达时 isError=true 返回不可达文案=面板信箱区降级依据。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Handler: deps.handlePanelMailbox,
		},
		{
			Name: panelToolEvents,
			Meta: appOnlyMeta(),
			Description: "桌面面板专用（app-only，模型不可见）：事件流尾窗——本地 .aiteam/events.jsonl 同机直读" +
				"（--events-file 定位，缺省=进程 cwd 下探；未定位=isError「事件源未定位」=面板事件区降级依据）。" +
				"page 缺省 1（最新窗）、limit 缺省 100 上限 1000，窗口化防大响应（64KiB structuredContent 限额）。" +
				"返回 {path,total,page,limit,pages,malformed,events:[事件行 JSON]}，事件行时序保持。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"page": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"description": "页码（缺省 1=最新窗；page N=往前第 N 窗）",
					},
					"limit": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     eventsMaxLimit,
						"description": "每窗行数（缺省 100，上限 1000）",
					},
				},
			},
			Handler: deps.handlePanelEvents,
		},
	}
}

// rejectIdentityOverride 面板观测面身份覆盖锁（点5）：显式传身份四参任一（非空
// 串）= invalidParamsError → -32602。
func rejectIdentityOverride(tool string, args map[string]any) error {
	for _, k := range []string{"project", "column", "session", "role"} {
		if _, ok := argString(args, k); ok {
			return invalidParams("%s 不接受身份覆盖参数 %s（面板观测定位域恒 server 启动默认身份）", tool, k)
		}
	}
	return nil
}

// handlePanelBoard 板上态快照：恒启动身份的 aiteam_status（mergeIdentity 空参数
// 表=启动默认——身份四头经 client 注入刷会话心跳=预期副作用）。
func (d *ToolDeps) handlePanelBoard(ctx context.Context, args map[string]any) (string, bool, error) {
	if err := rejectIdentityOverride(panelToolBoard, args); err != nil {
		return "", false, err
	}
	return d.handleStatus(ctx, map[string]any{})
}

// mailboxStatsData aiteam_panel_mailbox 输出（结构化摘要面——非 poll 透传：
// pending 只算计数、未读只留摘要窗）。
type mailboxStatsData struct {
	MailboxPosition int64              `json:"mailbox_position"`
	DialogPosition  int64              `json:"dialog_position"`
	Pending         int64              `json:"pending"`          // 拉取窗内 seq>位点计数
	Window          int                `json:"window"`           // 拉取窗内消息总数
	UnreadHead      []mailboxUnreadRow `json:"unread_head"`      // 最近未读（最新在前，≤20 条）
	UnreadTruncated bool               `json:"unread_truncated"` // 未读超摘要窗标记
}

type mailboxUnreadRow struct {
	Seq       int64           `json:"seq"`
	Kind      string          `json:"kind"`
	Level     string          `json:"level"`
	Sender    json.RawMessage `json:"sender"`
	CreatedAt string          `json:"created_at"`
	Body      string          `json:"body"` // rune 截 200+省略号
}

// handlePanelMailbox 信箱统计：poll 同源 query（启动身份信箱域+limit 500 缺省）
// → 结构化统计。
func (d *ToolDeps) handlePanelMailbox(ctx context.Context, args map[string]any) (string, bool, error) {
	if err := rejectIdentityOverride(panelToolMailbox, args); err != nil {
		return "", false, err
	}
	// M-60 Phase B T2：自解析链（启动身份齐=现状；裸形态=_meta 绑定解析两跳；
	// 双缺=态4 -32602 教学句）——恒启动身份锁面改解析链（manifest 退役前置）。
	ident, _, _, ok, err := d.resolveCallIdentity(ctx, map[string]any{})
	if !ok {
		return resolveFail(err)
	}
	q := url.Values{}
	q.Set("column", ident.Column)
	q.Set("role", ident.Role)
	q.Set("session", ident.Session)
	q.Set("limit", strconv.FormatInt(int64(defaultPollLimit), 10))
	var raw json.RawMessage
	if err := d.callClient(ident, "").Do(ctx, http.MethodGet, "/api/v1/mailbox?"+q.Encode(), nil, &raw); err != nil {
		return serveErrorResult(err)
	}
	var parsed struct {
		MailboxPosition int64 `json:"mailbox_position"`
		DialogPosition  int64 `json:"dialog_position"`
		Messages        []struct {
			Seq       int64           `json:"seq"`
			Kind      string          `json:"kind"`
			Level     string          `json:"level"`
			Body      string          `json:"body"`
			Sender    json.RawMessage `json:"sender"`
			CreatedAt string          `json:"created_at"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return serveErrorResult(fmt.Errorf("信箱响应解析失败: %w", err))
	}
	stats := mailboxStatsData{
		MailboxPosition: parsed.MailboxPosition,
		DialogPosition:  parsed.DialogPosition,
		Window:          len(parsed.Messages),
	}
	type unreadRef struct {
		idx int
		seq int64
	}
	var unread []unreadRef
	for i, m := range parsed.Messages {
		if m.Seq > parsed.MailboxPosition {
			stats.Pending++
			unread = append(unread, unreadRef{idx: i, seq: m.Seq})
		}
	}
	// 未读摘要窗：最新在前（seq DESC——与 serve 返回序解耦，显式排序）。
	sort.Slice(unread, func(a, b int) bool { return unread[a].seq > unread[b].seq })
	stats.UnreadTruncated = len(unread) > mailboxHeadMax
	if len(unread) > mailboxHeadMax {
		unread = unread[:mailboxHeadMax]
	}
	for _, u := range unread {
		m := parsed.Messages[u.idx]
		stats.UnreadHead = append(stats.UnreadHead, mailboxUnreadRow{
			Seq:       m.Seq,
			Kind:      m.Kind,
			Level:     m.Level,
			Sender:    m.Sender,
			CreatedAt: m.CreatedAt,
			Body:      truncateRunes(m.Body, mailboxBodyMaxRunes),
		})
	}
	b, err := json.Marshal(stats)
	if err != nil {
		return serveErrorResult(fmt.Errorf("信箱统计序列化失败: %w", err))
	}
	return string(b), false, nil
}

// truncateRunes rune 粒度截断（超限截 maxRunes+省略号——多字节安全，hook 侧
// hookFirstLineTruncated 同哲学）。
func truncateRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

// eventsWindowData aiteam_panel_events 输出（尾窗+分页账面）。
type eventsWindowData struct {
	Path      string            `json:"path"`
	Total     int               `json:"total"` // 可解析事件行数（窗与分页的唯一基数）
	Page      int               `json:"page"`
	Limit     int               `json:"limit"`
	Pages     int               `json:"pages"`     // ceil(total/limit)
	Malformed int               `json:"malformed"` // 非 JSON 行数（独立观测键，不入窗基）——审查 P1-1：窗基与切片基数必须同源（可解析行数），物理行基数切可解析切片会越界
	Events    []json.RawMessage `json:"events"`    // 本窗事件行（时序保持，只含可解析行）
}

// ResolveEventsFile 事件文件定位回落链（spec §1.4）：①--events-file 显式路径
// 优先；②缺省=进程 cwd 下探 .aiteam/events.jsonl（存在才命中）；均未命中=
// ("",false)——调用方按「事件源未定位」降级口径处理（面板区C 降级，不阻断其余
// 两分区）。使用时解析（非启动期冻结）——工作区事件文件可后建。
func (d *ToolDeps) ResolveEventsFile() (string, bool) {
	if d.EventsFile != "" {
		return d.EventsFile, true
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", false
	}
	p := filepath.Join(wd, ".aiteam", "events.jsonl")
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p, true
	}
	return "", false
}

// handlePanelEvents 事件流尾窗：读 events.jsonl 全量行→分页窗口化返回（窗口化
// 规避 8MiB 资源读限额与 64KiB structuredContent 限额）。文件未建（路径已定位）
// =合法空窗；源未定位=isError 降级文案。
func (d *ToolDeps) handlePanelEvents(_ context.Context, args map[string]any) (string, bool, error) {
	if err := rejectIdentityOverride(panelToolEvents, args); err != nil {
		return "", false, err
	}
	path, ok := d.ResolveEventsFile()
	if !ok {
		return "事件源未定位（--events-file 未指定且 <cwd>/.aiteam/events.jsonl 不存在）", true, nil
	}
	page := int64(1)
	if raw, present := args["page"]; present && raw != nil {
		v, err := argInt64(args, "page")
		if err != nil || v < 1 {
			return "", false, invalidParams("aiteam_panel_events page 须为正整数（缺省 1=最新窗）")
		}
		page = v
	}
	limit := int64(eventsDefaultLimit)
	if raw, present := args["limit"]; present && raw != nil {
		v, err := argInt64(args, "limit")
		if err != nil || v < 1 || v > eventsMaxLimit {
			return "", false, invalidParams("aiteam_panel_events limit 须为 1~%d（缺省 %d）", eventsMaxLimit, eventsDefaultLimit)
		}
		limit = v
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// 路径已定位、文件未建：首事件落盘前的合法空态（非降级）。
			b, _ := json.Marshal(eventsWindowData{
				Path: path, Page: int(page), Limit: int(limit), Events: []json.RawMessage{},
			})
			return string(b), false, nil
		}
		return serveErrorResult(fmt.Errorf("事件文件读取失败: %w", err))
	}

	out := eventsWindowData{
		Path: path, Page: int(page), Limit: int(limit), Events: []json.RawMessage{},
	}
	for _, line := range splitJSONLines(data) {
		var v json.RawMessage
		if json.Unmarshal(line, &v) != nil {
			out.Malformed++
			continue
		}
		out.Total++
		out.Events = append(out.Events, v)
	}
	out.Pages = (out.Total + int(limit) - 1) / int(limit)

	// 尾窗切片（时序保持）：page p 取倒数第 p 窗——窗=[total-p*limit, total-(p-1)*limit)。
	start := out.Total - int(page)*int(limit)
	if start < 0 {
		start = 0
	}
	end := out.Total - (int(page)-1)*int(limit)
	if end > out.Total {
		end = out.Total
	}
	if start >= end { // 越界页=空窗（页账面照给，面板可钳制）
		out.Events = []json.RawMessage{}
	} else {
		var window []json.RawMessage
		for _, ev := range out.Events[start:end] {
			window = append(window, ev)
		}
		out.Events = window
	}
	b, err := json.Marshal(out)
	if err != nil {
		return serveErrorResult(fmt.Errorf("事件窗序列化失败: %w", err))
	}
	return string(b), false, nil
}

// splitJSONLines 按行切 JSONL（剥 \r——CRLF 容错；空白行跳过不计 total）。
func splitJSONLines(data []byte) [][]byte {
	var lines [][]byte
	for _, line := range splitLines(data) {
		trimmed := trimSpaceBytes(line)
		if len(trimmed) == 0 {
			continue
		}
		lines = append(lines, trimmed)
	}
	return lines
}

// splitLines 字节级 \n 切分（末段空跳过——尾换行不产空段）。
func splitLines(data []byte) [][]byte {
	var out [][]byte
	start := 0
	for i, b := range data {
		if b == '\n' {
			out = append(out, data[start:i])
			start = i + 1
		}
	}
	if start < len(data) {
		out = append(out, data[start:])
	}
	return out
}

// trimSpaceBytes 去行首尾空白（含 \r）。
func trimSpaceBytes(line []byte) []byte {
	lo, hi := 0, len(line)
	for lo < hi && isSpaceByte(line[lo]) {
		lo++
	}
	for hi > lo && isSpaceByte(line[hi-1]) {
		hi--
	}
	return line[lo:hi]
}

func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '\v' || b == '\f'
}
