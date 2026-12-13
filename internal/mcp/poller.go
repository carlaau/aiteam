package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"time"

	"aiteam/internal/client"
)

// poller.go —— 订阅推送轮询器（v0.5.2 Phase 3 T2 有状态化核心，spec §2.2）：
// 有订阅者时单 goroutine 周期 diff 两源——serve 摘要（板上态/信箱统计投影，
// ServeDigest 注入）与 events.jsonl 签名（mtime+size，EventsPath 注入）；任一源
// 变更 → notifications/resources/updated（{uri}）。
//
// 五点落位（spec §2.2 + 任务书 T2②，各配一条单测见 resources_test.go）：
//   点1 unsubscribe 停轮询  → server.go handleResourcesUnsubscribe 末个退订
//     stopPollerLocked（cancel+join 后才写退订应答——应答之后零残余通知）；
//   点2 stdout 写互斥       → server.go writeMessage 统一 s.outMu（本文件 emit
//     出口经 server.writeNotification 同锁）；
//   点3 生命周期四口        → 启动=首个 subscribe（startPollerLocked）/停止=末个
//     unsubscribe（stopPollerLocked）/ctx 取消=pollCtx 派生自 Serve ctx 即刻退/
//     EOF 收场=Serve defer stopPoller；
//   点4 不可达退避+噪音控制 → 本文件 run：指数退避（interval×2 封顶 MaxBackoff）+
//     诊断只在状态切换写一行（失败入态 1 行、恢复出态 1 行，不逐轮刷屏）；
//     serve 摘要失败不入 diff（不可达相位零误推）；serve 面退避期事件面同拍慢化
//     （单 goroutine 周期制，v1 口径——事件区数据不受损只滞后一个退避拍）。
//   点5 轮询身份副作用      → ServeDigest 经 ToolDeps 启动身份发请求（serve 心跳
//     中间件每轮刷 last_seen_at=预期副作用）；面板观测面拒身份覆盖锁死定位域
//     （paneltools.go rejectIdentityOverride——防把心跳刷进他栏）。
//
// 基线语义：poller goroutine 起跑先建基线（不等首个 tick）——基线=订阅时刻状态，
// 订阅后任何变更必推送、订阅前状态不误推。变更检测以「签名串不等」为判（摘要为
// canonical 投影串：时钟流逝面不入摘要——generated_at/last_seen_at/lost_for_sec
// 等纯时间流逝不构成「变更」，防每拍空推）。

// 生产装配默认值（spec §2.2 建议 5s；退避封顶裁量 60s）。
const (
	defaultPollInterval = 5 * time.Second
	defaultMaxBackoff   = 60 * time.Second
)

// ChangePoller 订阅推送轮询器。零值不可用——经 NewChangePoller（生产装配，取
// ToolDeps 默认数据源）或字面构造（测试注入式数据源）。
// 数据源字段在 poller 运行期只读；emit/diag 出口由 Server.Serve 绑定（单次调用
// 语义，handleLine 与绑定时序无并发）。
type ChangePoller struct {
	Interval   time.Duration // 基础轮询间隔（≤0 落 defaultPollInterval）
	MaxBackoff time.Duration // 退避封顶（<Interval 落 Interval）

	// ServeDigest serve 摘要签名函数：返回 canonical 投影串；error=不可达/拒绝
	// （入退避，不入 diff）。nil=禁 serve 源（仅事件面）。
	ServeDigest func(ctx context.Context) (string, error)
	// EventsPath events.jsonl 路径解析（--events-file 回落链）：ok=false=事件源
	// 未定位（签名恒空=事件面不参与 diff）。nil=禁事件源。
	EventsPath func() (string, bool)

	// 出口（Server.Serve 绑定）：
	emit func(uri string)              // 变更推送（server.writeNotification）
	diag func(format string, a ...any) // stderr 诊断（噪音控制由 run 保证）
}

// PollIntervalOverride 轮询间隔测试窄门（M-52 P3①，task-m54-watch-enhance T5）：
// 非零值时生产装配 NewChangePoller 采用注入值——直调链全环测试（runMCP→Serve 真
// 环）注入短间隔观测真拍推送（测试时长收敛，5s 真拍不可观测的缺口补齐）；零值=
// defaultPollInterval 生产默认零变化（红线）。types.NowUTC var 注入点同形态先例。
var PollIntervalOverride time.Duration

// NewChangePoller 生产装配：数据源取自 ToolDeps——serve 摘要=启动身份拉 #17+#10
// canonical 投影；事件源=--events-file 回落链（ResolveEventsFile 使用时解析，
// 未定位=事件面不参与 diff）。间隔=测试窄门覆盖值或 spec 建议值。
func NewChangePoller(deps *ToolDeps) *ChangePoller {
	interval := defaultPollInterval
	if PollIntervalOverride > 0 {
		interval = PollIntervalOverride
	}
	return &ChangePoller{
		Interval:    interval,
		MaxBackoff:  defaultMaxBackoff,
		ServeDigest: deps.ServeDigest,
		EventsPath:  deps.ResolveEventsFile,
	}
}

// bind 装配出口（Serve 入口单次调用）。
func (p *ChangePoller) bind(emit func(uri string), diag func(format string, a ...any)) {
	p.emit = emit
	p.diag = diag
}

func (p *ChangePoller) diagf(format string, a ...any) {
	if p.diag != nil {
		p.diag(format, a...)
	}
}

// sanitizePollDiagErr 退避诊断脱敏（M-52 P3④）：UnreachableError.Error() 含
// server=<addr> 具体地址——CLI stderr 面需要它定位连接问题，MCP stderr 面同源
// 透传即把宿主环境地址写进 MCP 宿主日志（信息面泄漏）；轮询诊断收敛为类别短语，
// 其余错误类型（JSON 解析错等）不含地址原样透传。
func sanitizePollDiagErr(err error) string {
	var ue *client.UnreachableError
	if errors.As(err, &ue) {
		return "服务不可达（网络层失败，目标地址略）"
	}
	return err.Error()
}

// run 轮询主环（独立 goroutine）：先建基线再周期 diff；任一源变更推一条通知
// （同拍双源变更合并单推——面板重拉即覆盖全部分区，无需双推）。退出的唯一归途
// 是 ctx 取消（点1/点3 的停与收场都以 cancel 触达本环）；done 在 goroutine 退出
// 时关闭，供 stopPollerLocked join。
func (p *ChangePoller) run(pctx context.Context, done chan<- struct{}) {
	defer close(done)
	interval := p.Interval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	maxBackoff := p.MaxBackoff
	if maxBackoff < interval {
		maxBackoff = interval
	}
	haveServe, lastServe := false, ""
	haveEvents, lastEvents := false, ""
	serving := true // 乐观初值：首轮失败即入态一行诊断

	// 基线轮（订阅时刻状态，不比对不推送）。
	interval = p.pollOnce(pctx, true, &haveServe, &lastServe, &haveEvents, &lastEvents, &serving, interval, maxBackoff)
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-pctx.Done():
			return
		case <-timer.C:
		}
		interval = p.pollOnce(pctx, false, &haveServe, &lastServe, &haveEvents, &lastEvents, &serving, interval, maxBackoff)
		timer.Reset(interval)
	}
}

// pollOnce 单轮：拉两源→比对→推送→回下一拍间隔。baseline=true 为基线轮（只记
// 不比）。serve 失败退避且不入 diff；事件面不随 serve 失败中断（面板区C 不受
// 影响口径）。返回值=下一拍间隔（成功/基线=基础间隔，失败=指数退避封顶）。
func (p *ChangePoller) pollOnce(
	pctx context.Context, baseline bool,
	haveServe *bool, lastServe *string,
	haveEvents *bool, lastEvents *string,
	serving *bool, interval, maxBackoff time.Duration,
) time.Duration {
	changed := false
	if p.ServeDigest != nil {
		sig, err := p.ServeDigest(pctx)
		if err != nil {
			if *serving {
				p.diagf("轮询 serve 摘要失败，转指数退避（封顶 %v；状态切换才写诊断不逐轮刷屏）: %s", maxBackoff, sanitizePollDiagErr(err))
				*serving = false
			}
			interval = min(interval*2, maxBackoff)
		} else {
			if !*serving {
				p.diagf("serve 摘要恢复，退避复位 %v", p.Interval)
				*serving = true
			}
			interval = p.Interval
			if *haveServe && !baseline && sig != *lastServe {
				changed = true
			}
			*lastServe = sig
			*haveServe = true
		}
	}
	if p.EventsPath != nil {
		sig := ""
		if path, ok := p.EventsPath(); ok {
			sig = eventsFileSignature(path)
		}
		if *haveEvents && !baseline && sig != *lastEvents {
			changed = true
		}
		*lastEvents = sig
		*haveEvents = true
	}
	if changed && !baseline {
		p.emit(panelResourceURI) // v1 单面板资源；同拍多源变更合并单推
	}
	return interval
}

// eventsFileSignature 事件文件变更签名：mtime(纳秒)+size——任一变化即视为变更
// （追加写两值必变）；文件暂不存在="missing"（首建亦算变更）。路径不可解析面由
// EventsPath ok=false 拦截（签名恒空=事件面不参与 diff）。
func eventsFileSignature(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%d:%d", st.ModTime().UnixNano(), st.Size())
}

// ─────────────────────────────────────────────────────────────────────────────
// Server 侧轮询生命周期（点1/点3 的机制落位；subs/poll 句柄只被主环 goroutine
// 触达——mutex 是防御性收敛：订阅面与收场面同一把锁表态，读侧断言免竞态）
// ─────────────────────────────────────────────────────────────────────────────

// startPollerLocked 首个订阅起轮询 goroutine（须持 s.mu；pctx 派生自 serveCtx
// ——ctx 取消口）。poller 未装配（旧 NewServer 形态）=订阅只登记不推送（无推送
// 面）；serveCtx 为空（Serve 未入环，测试直调 handler）=不起轮询。
func (s *Server) startPollerLocked() {
	if s.poller == nil || s.pollDone != nil || s.serveCtx == nil {
		return
	}
	pctx, cancel := context.WithCancel(s.serveCtx)
	done := make(chan struct{})
	s.pollCancel = cancel
	s.pollDone = done
	go s.poller.run(pctx, done)
}

// stopPollerLocked 停轮询（须持 s.mu）：cancel+join（等 goroutine 退出关闭
// done）后才清句柄——调用方（退订应答/EOF 收场）返回后零残余通知与零残余写。
func (s *Server) stopPollerLocked() {
	if s.pollDone == nil {
		return
	}
	s.pollCancel()
	<-s.pollDone
	s.pollCancel = nil
	s.pollDone = nil
}

// pollRunning 轮询在跑（测试断言面）。
func (s *Server) pollRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pollDone != nil
}

// pollDoneChan 轮询 goroutine 的 done 通道（ctx 取消口断言面：通道关闭=goroutine
// 已退出）。
func (s *Server) pollDoneChan() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pollDone
}

// ─────────────────────────────────────────────────────────────────────────────
// serve 摘要投影（ToolDeps 数据源——复用 Phase 2 client 语义，启动身份恒定）
// ─────────────────────────────────────────────────────────────────────────────

// boardDigest / mailboxDigest 摘要投影：只取「变更才推」的语义键——时钟流逝面
// （generated_at/last_seen_at/lost_for_sec/latest.created_at 等）一律不入摘要
// （TestServeDigestIgnoresClockChurn 锁定）：否则每拍空推（面板刷了也看不到
// 差异=无效刷新）。消息到达改 messages 尾 seq/计数、ack 改位点、哨兵活性翻转改
// sentinel 态、block 到达改 blocks——全在投影键内。
type boardDigest struct {
	Mailboxes []digestMailbox `json:"mailboxes"`
	Blocks    int             `json:"blocks"`
	Sessions  []digestSession `json:"sessions"`
}

type digestMailbox struct {
	Role      string `json:"role"`
	Pending   int64  `json:"pending"`
	Position  int64  `json:"position"`
	Sentinel  string `json:"sentinel"`
	LatestSeq int64  `json:"latest_seq"` // latest=nil（无消息）=0
}

type digestSession struct {
	Name          string `json:"name"`
	Alive         bool   `json:"alive"`
	UnreadMailbox int64  `json:"unread_mailbox"`
	UnreadDialog  int64  `json:"unread_dialog"`
}

type mailboxDigest struct {
	MailboxPosition int64 `json:"mailbox_position"`
	DialogPosition  int64 `json:"dialog_position"`
	MsgCount        int   `json:"msg_count"`
	LastSeq         int64 `json:"last_seq"`
}

// ServeDigest 轮询 serve 摘要签名：启动身份拉 #17（mode=column 定位域）+#10
// （信箱域）→ canonical 投影串。error=请求失败/响应非法（调用方退避）。
// 客户端未装配（零值 ToolDeps）=恒空签名（serve 源惰性禁用）。
func (d *ToolDeps) ServeDigest(ctx context.Context) (string, error) {
	if d.Client == nil {
		return "", nil
	}
	q := url.Values{}
	q.Set("mode", "column")
	q.Set("project", d.Identity.Project)
	q.Set("column", d.Identity.Column)
	var statusRaw json.RawMessage
	if err := d.withIdentity(d.Identity).Do(ctx, "GET", "/api/v1/status?"+q.Encode(), nil, &statusRaw); err != nil {
		return "", err
	}
	board, err := projectBoardDigest(statusRaw)
	if err != nil {
		return "", err
	}
	mq := url.Values{}
	mq.Set("column", d.Identity.Column)
	mq.Set("role", d.Identity.Role)
	mq.Set("session", d.Identity.Session)
	mq.Set("limit", "500")
	var mboxRaw json.RawMessage
	if err := d.withIdentity(d.Identity).Do(ctx, "GET", "/api/v1/mailbox?"+mq.Encode(), nil, &mboxRaw); err != nil {
		return "", err
	}
	mbox, err := projectMailboxDigest(mboxRaw)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(struct {
		Board   boardDigest   `json:"board"`
		Mailbox mailboxDigest `json:"mailbox"`
	}{Board: board, Mailbox: mbox})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// projectBoardDigest #17 响应 → 板面投影（mode=column 定位域=projects[0].
// columns[0]；空域=空投影不报错）。响应非法 JSON=error。
func projectBoardDigest(raw json.RawMessage) (boardDigest, error) {
	var parsed struct {
		Projects []struct {
			Columns []struct {
				Mailboxes []struct {
					Role     string `json:"role"`
					Pending  int64  `json:"pending"`
					Position int64  `json:"position"`
					Sentinel string `json:"sentinel"`
					Latest   *struct {
						Seq int64 `json:"seq"`
					} `json:"latest"`
				} `json:"mailboxes"`
			} `json:"columns"`
			Sessions []struct {
				Name          string `json:"name"`
				Alive         bool   `json:"alive"`
				UnreadMailbox int64  `json:"unread_mailbox"`
				UnreadDialog  int64  `json:"unread_dialog"`
			} `json:"sessions"`
		} `json:"projects"`
		BlockUnreceipted []json.RawMessage `json:"block_unreceipted"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return boardDigest{}, fmt.Errorf("板上态响应解析失败: %w", err)
	}
	var d boardDigest
	d.Blocks = len(parsed.BlockUnreceipted)
	if len(parsed.Projects) > 0 && len(parsed.Projects[0].Columns) > 0 {
		col := parsed.Projects[0].Columns[0]
		for _, mb := range col.Mailboxes {
			latest := int64(0)
			if mb.Latest != nil {
				latest = mb.Latest.Seq
			}
			d.Mailboxes = append(d.Mailboxes, digestMailbox{
				Role: mb.Role, Pending: mb.Pending, Position: mb.Position,
				Sentinel: mb.Sentinel, LatestSeq: latest,
			})
		}
		for _, se := range parsed.Projects[0].Sessions {
			d.Sessions = append(d.Sessions, digestSession{
				Name: se.Name, Alive: se.Alive,
				UnreadMailbox: se.UnreadMailbox, UnreadDialog: se.UnreadDialog,
			})
		}
	}
	return d, nil
}

// projectMailboxDigest #10 响应 → 信箱面投影（消息只取计数与尾 seq——正文不入
// 摘要，摘要体积与消息量解耦）。
func projectMailboxDigest(raw json.RawMessage) (mailboxDigest, error) {
	var parsed struct {
		MailboxPosition int64 `json:"mailbox_position"`
		DialogPosition  int64 `json:"dialog_position"`
		Messages        []struct {
			Seq int64 `json:"seq"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return mailboxDigest{}, fmt.Errorf("信箱响应解析失败: %w", err)
	}
	d := mailboxDigest{
		MailboxPosition: parsed.MailboxPosition,
		DialogPosition:  parsed.DialogPosition,
		MsgCount:        len(parsed.Messages),
	}
	for _, m := range parsed.Messages {
		if m.Seq > d.LastSeq {
			d.LastSeq = m.Seq
		}
	}
	return d, nil
}
