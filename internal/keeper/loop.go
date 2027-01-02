// loop.go —— keeper 常驻主环（b1-spec R3/AC3+AC7，M-44）：tick 巡检+事件双驱动、
// 「不顶替+退让」挂载策略、watch 子进程契约判定（R3.6 表逐格）、在途子哨兵单实例、
// 重复命中退避（登记表 MaxEventSeqByCoordinate）、keeper-managed.json 声明面。
//
// 结构裁定（循 watch.go runWatch(deps) 注入惯例）：Loop 依赖经 NewLoop 注入——
// HTTP 客户端（httptest 桩）、logger、tick 间隔（测试超长值灭自转）、手动 tick
// 触发器（测试同步驱动）、命中 handler（T4 交接面）、watch 可执行文件覆写点
// （测试 re-exec 桩）。测试基建见 loop_test.go 头注（桩哨兵机制）。
package keeper

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"aiteam/internal/store"
)

// KeeperManagedFile keeper 管辖声明文件名（R7.2 句①判定面）：keeper 每 tick 核
// 坐标清单时确保每坐标 cwd/.aiteam/ 下在位；文件不在=未入管辖语义锚（AI 自挂）。
const KeeperManagedFile = "keeper-managed.json"

// WatchHit watch --json 命中摘要元素（wire 形态对齐 cli.watchHit / server 端
// store.Hit：seq/level/kind/target_role 四键；keeper 包内自定义不 import internal/cli
// ——cli 包 import keeper 组入口面会反向成环）。
type WatchHit struct {
	Seq        int64  `json:"seq"`
	Level      string `json:"level"`
	Kind       string `json:"kind"`
	TargetRole string `json:"target_role"`
}

// HitHandlerFunc 命中事件交接接口：handler(coord, hits, eventSeq) error。
// eventSeq=该命中批次最大消息 seq（幂等键载体）。命中事件的登记排队与回合拉起
// 归 T4 实现本接口（T3 交接点）；T3 测试经桩 handler 断言调用时序与退避行为。
type HitHandlerFunc func(coord KeeperTarget, hits []WatchHit, eventSeq int64) error

// LoopOpts 主环构造选项（测试注入面；零值=生产形态）。
type LoopOpts struct {
	HTTPClient *http.Client    // 缺省 keeper 统一客户端（UA 横切见 config.go doRequest）
	Logger     *slog.Logger    // 缺省 slog.Default()
	Interval   time.Duration   // tick 间隔覆写；0=cfg.IntervalSeconds 秒（测试注入超长值灭 ticker 自转）
	TickNow    <-chan struct{} // 手动 tick 触发器（双驱动的事件唤醒注入位；nil=仅定时驱动）
	Handler    HitHandlerFunc  // 命中事件交接（T4 消费；nil=命中只记日志——T3 装配面为空）
	// OnTick 每 tick 末尾回调（P1-4 读信失败重试动线：装配面接 HitHandler.Dispatch
	// ——读信失败保持 queued 的行由此在下一 tick 重新拉起续跑，tick 间隔即天然
	// 退避；dispatch 停机位与同坐标单飞闸照用，零热循环）。nil=不回调。
	OnTick   func()
	SpawnBin string // watch 子进程可执行文件覆写；空=keeper 自身 os.Executable()（R3.6）
}

// Loop keeper 常驻主环：tick 巡检每坐标哨兵活性（R3.8 稳态=每 tick 每坐标恰一次
// status 查询），无活哨兵坐标 spawn watch 子进程代挂（同坐标至多一个在途，含注册
// 飞行期）；子进程退出经 R3.6 契约判定——命中事件退避核验后交 handler，横幅/退让/
// 失败等其余形态记日志等下轮 tick（tick 间隔即天然退避）。
type Loop struct {
	cfg      *KeeperConfig
	st       *store.Store
	httpc    *http.Client
	logger   *slog.Logger
	handler  HitHandlerFunc
	onTick   func()
	spawnBin string
	interval time.Duration
	tickNow  <-chan struct{}
	notifier *notifier // v0.6-M63 W-A T4 通报面（判死重建/serve 恢复补报——进程内 client POST）

	// serveReachability serve 可达性记账（keeper 级单账——T4 缺口②收编）：
	// 连续不可达 tick 数与「已升级 ERROR」标志；恢复 tick 时按标志补发一次性
	// important 通报（代表身份=首个管辖坐标，非每坐标一条噪声）。
	serveFailTicks int
	serveErrored   bool

	// backoff 命中退避记账（W-C M-66）：坐标键→退避态——同 event_seq 重复命中
	// 后值守型 spawn 间隔按退避序列递增（指数 1/2/4/8/16 tick 上限 16，候裁 e）；
	// 退避期内每 tick 轻查该坐标信箱 pending（status 既有数据零 spawn）pending
	// 异动（新 seq 出现或清零）立即解除恢复即时 spawn（P1-4 方案 b——探测频率
	// 不变、驻留归零的反噬面消除）。重启清零=新值守周期（可接受）；crash-loop
	// 边界显式声明=退避失效回每 tick spawn（crash-loop 本身属更上游故障）。
	// **force 重建不受本记账约束**（输入态天然分离：force=残值行在+pid 死，
	// 退避=行删后 respawn——复审已核，候裁 e）；位点预推进方案否决（未消费先
	// 推进=吞信风险，红线：位点推进只归 ack 零例外）。非 keeper 自挂场景零变化。
	backoff map[string]*spawnBackoff

	mu       sync.Mutex
	inFlight map[string]struct{} // 坐标键→在途子哨兵（spawn 起至收割止，含注册飞行期）

	// wg watch 树收割计数（v0.6.1 P2-2 方案，M-47 P3-5 Unix 孤儿面顺带根治）：
	// spawnWatch 全路径（含 spawn 失败）各计一，收割 goroutine 完成 KillTree→
	// Wait→Release 收尾后归还；Run 在 ctx 取消后等 wg 归零才返回——「树收净」
	// 从 Job 关闭兜底（进程退出时灭残留）升格为同步面（StopPending 排空声明把
	// watch 树计入；前台停机等树收再返回=红线 5 显式声明的有意行为变化，非回归）。
	wg sync.WaitGroup
}

// spawnBackoff 单坐标退避态：lastSeq=记账事件序号（同 seq 连续命中才加深）；
// hits=该 seq 连续命中次数；skip=剩余跳过 tick 数（值守型 spawn 间隔）；pendingBase=
// 退避期 pending 基准（-1=未定基准——首轮轻查落基准，异动判定基准对拍）。
type spawnBackoff struct {
	lastSeq     int64
	hits        int
	skip        int
	pendingBase int64
}

// backoffTicksMax 退避序列上限（候裁 e：30s tick×16≈8min 深退避；新 seq/清零
// 立即解除使深退避无感知盲区）。
const backoffTicksMax = 16

// backoffTicks 退避序列（指数 1/2/4/8/16 tick——n=第 n 次同 seq 重复命中）。
func backoffTicks(n int) int {
	t := 1
	for i := 1; i < n && t < backoffTicksMax; i++ {
		t *= 2
	}
	if t > backoffTicksMax {
		t = backoffTicksMax
	}
	return t
}

// NewLoop 装配主环（依赖缺省补全见 LoopOpts 注）。
func NewLoop(cfg *KeeperConfig, st *store.Store, opts LoopOpts) *Loop {
	l := &Loop{
		cfg:      cfg,
		st:       st,
		httpc:    opts.HTTPClient,
		logger:   opts.Logger,
		handler:  opts.Handler,
		onTick:   opts.OnTick,
		spawnBin: opts.SpawnBin,
		interval: opts.Interval,
		tickNow:  opts.TickNow,
		inFlight: map[string]struct{}{},
		backoff:  map[string]*spawnBackoff{},
	}
	if l.httpc == nil {
		l.httpc = newKeeperHTTPClient()
	}
	if l.logger == nil {
		l.logger = slog.Default()
	}
	if l.interval <= 0 {
		l.interval = time.Duration(cfg.IntervalSeconds) * time.Second
	}
	l.notifier = newNotifier(cfg, l.httpc, l.logger)
	return l
}

// Run 主环运行（阻塞至 ctx 取消——RunKeeper 信号面挂钩此 ctx）：启动即首 tick
// （快速接管，不等首个定时到点），此后定时 tick+手动触发双路。
// v0.6-M63 W-A T4：启动日志明示「接管残值窗最长约 45s」句——查岗判死 --force
// 重建受残值窗与 tick 周期共同约束（哨兵失活阈值 15s+tick 30s≈45s 最长静默窗）。
func (l *Loop) Run(ctx context.Context) error {
	l.logger.Info("keeper 主环启动",
		"interval", l.interval.String(), "targets", len(l.cfg.Targets),
		"note", "查岗判死接管：哨兵残值窗内 --force 重建，接管残值窗最长约 45s（interval+哨兵失活阈值量级）")
	l.tick(ctx) // 启动即首巡检
	ticker := time.NewTicker(l.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			l.logger.Info("keeper 主环停机")
			// P2-2 树收同步面（v0.6.1）：等全部在途 watch 收割 goroutine 完成
			// KillTree→Wait→Release 才返回（Unix 孤儿面根治；Windows 由 Job 兜底
			// 升格为显式等齐）——Run 返回=树收净，服务停机排空声明可把 watch 树
			// 计入（候裁 a），前台停机等树收=红线 5 有意行为变化显式声明。
			l.wg.Wait()
			return nil
		case <-ticker.C:
			l.tick(ctx)
		case <-l.tickNow:
			l.tick(ctx)
		}
	}
}

// tick 一轮巡检：managed 声明面落位（R7.2 句①判定面）→逐坐标核哨兵活性（坐标
// 清单序，单 goroutine 串行——同坐标强制串行的进程内前提）→tick 末尾唤醒队列
// 调度（P1-4：读信失败保持 queued 的行唯一不依赖新命中事件的续跑动线；ctx 已
// 取消则不回调——dispatch 停机位双保险）。
// v0.6-M63 W-A T4 缺口②：serve 可达性 keeper 级记账——任一坐标查询失败=本轮
// 不可达（serve 进程级故障形态）；连续 N tick（notifyUnreachableTicks=3）升级
// ERROR，恢复 tick 补发一次性 important 通报（keeper 级单通报代表身份）。
func (l *Loop) tick(ctx context.Context) {
	l.ensureManagedFiles(ctx)
	unreachable := false
	for _, t := range l.cfg.Targets {
		if ctx.Err() != nil {
			return
		}
		if err := l.tickTarget(ctx, t); err != nil {
			unreachable = true
		}
	}
	l.recordServeReachability(ctx, unreachable)
	if l.onTick != nil {
		l.onTick()
	}
}

// recordServeReachability serve 可达性记账（keeper 级单账）：连续不可达达 N tick
// 升级 ERROR（每轮 Warn 刷屏降噪为一发 ERROR）；恢复 tick 时按标志补发一次性
// important 通报（缺口②收编——「零重建零通报」根治面）。
func (l *Loop) recordServeReachability(ctx context.Context, unreachable bool) {
	if unreachable {
		l.serveFailTicks++
		if l.serveFailTicks >= notifyUnreachableTicks && !l.serveErrored {
			l.serveErrored = true
			l.logger.Error("serve 连续多 tick 不可达——值守链中断（查询/重建全部停摆，请核 serve 进程）",
				"consecutive_ticks", l.serveFailTicks, "threshold", notifyUnreachableTicks)
		}
		return
	}
	if l.serveErrored {
		// 恢复 tick：补发一次性 important 通报（keeper 级单通报代表身份=首个管辖
		// 坐标——非每坐标一条噪声；通报键时间窗去重防反复抖动刷信）。
		l.logger.Info("serve 已恢复可达——补发恢复通报")
		l.serveFailTicks = 0
		l.serveErrored = false
		if rep := l.notifyRestore(ctx); rep != "" {
			l.logger.Info("serve 恢复通报已落信箱", "detail", rep)
		}
	}
	l.serveFailTicks = 0
}

// notifyRestore serve 恢复通报（代表身份=首个管辖坐标四参复用既有会话行——避开
// M-58 声明端窗名闸；进程内 client POST，候裁 f 实现路径）。
func (l *Loop) notifyRestore(ctx context.Context) string {
	if len(l.cfg.Targets) == 0 {
		return ""
	}
	t := l.cfg.Targets[0]
	return l.notifier.notify(ctx, t,
		"keeper 通报：serve 已恢复可达——值守巡检恢复（此前连续多 tick 不可达已升级 ERROR；本通报为恢复一次性补报）")
}

// notifyUnreachableTicks serve 不可达 ERROR 升级阈值（候裁 e/f 定案 N=3——30s tick
// ≈90s 连续不可达才升级，防瞬时抖动刷错）。
const notifyUnreachableTicks = 3

// tickTarget 单坐标巡检：活性查询（HTTP status，R3.8 每 tick 每坐标恰一次）→
// 无活哨兵才尝试 spawn（「不顶替」；在途单实例闸在 spawnWatch 入口再核一道——
// 注册飞行期 status 尚无行，进程内 map 是该窗口的判定面）。
// v0.6-M63 W-A T4（P0-1 路 B）：「alive AND 同机三重真身核」——serve 侧 evidence
// 分级消费：verified=查岗为活零动作；degraded=查岗判死（同机 pid 死/复用而 ping
// 残值仍活）→spawn 带 --force 接管（语义=查岗证据优先于 ping 残值：「永不顶替」
// 收窄为「不顶替查岗为活的哨兵」；takeover SQL 已有 M-41 测试锚；同 tick 至多一发
// =tickTarget 每坐标每 tick 恰一次 spawnWatch+inFlight 单飞闸+仅查岗判死分支
// 三重闸）；residual=查岗证据不可用（跨机/pid 缺失/存量行）——退回 ping 残值
// 语义现行为（跨机形态行为等价现状红线）。W-C 起退避记账挂 spawn 间隔（force
// 重建不受命中退避记账约束——输入态天然分离，候裁 e）。
// 返回 error=serve 不可达面（tick 汇总计账；其余非错误态 nil）。
func (l *Loop) tickTarget(ctx context.Context, t KeeperTarget) error {
	key := CoordinateKey(t)
	alive, degraded, pending, err := l.querySentinelAlive(ctx, t)
	if err != nil {
		l.logger.Warn("哨兵活性查询失败（本轮跳过，等下轮 tick）",
			"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role, "err", err)
		return err
	}
	if alive && !degraded {
		// 查岗为活（verified）或查岗证据不可用（residual ping 语义）——不顶替；
		// 活行在=重复命中退避态无意义（watch 已在岗），退避记账顺手清（新值守
		// 周期由下次重复命中重新起算）。
		l.clearBackoff(key)
		return nil
	}
	if degraded {
		l.logger.Warn("查岗判死（serve evidence=degraded：同机 pid 死/复用而 ping 残值仍活）——--force 接管重建（同 tick 至多一发）",
			"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role)
		l.notifier.notifyDeadRebuild(ctx, t)
		l.spawnWatch(ctx, t, true) // force 重建不受命中退避记账约束（输入态天然分离，候裁 e）
		return nil
	}
	// 值守型 spawn 路径（!alive）：命中退避判定（W-C M-66）——退避期内轻查
	// pending（同一次 status 响应既有数据零 spawn 零额外请求）异动即解除。
	l.mu.Lock()
	b := l.backoff[key]
	if b != nil && b.skip > 0 {
		if b.pendingBase >= 0 && pending != b.pendingBase {
			// pending 异动（新 seq 出现或 ack 清零）——立即解除恢复即时 spawn
			//（探测频率不变、驻留归零的反噬面消除；退避期新消息感知延迟≤1 tick）。
			l.logger.Info("退避解除（信箱 pending 异动）——恢复即时 spawn",
				"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role,
				"pending_base", b.pendingBase, "pending_now", pending)
			delete(l.backoff, key)
			b = nil
		} else {
			if b.pendingBase < 0 {
				b.pendingBase = pending // 首轮轻查落基准（退避进入时点 pending 面）
			}
			b.skip--
			l.logger.Info("重复命中退避期——本轮跳过值守型 spawn（轻查 pending 无异动）",
				"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role,
				"skip_left", b.skip, "pending", pending)
			l.mu.Unlock()
			return nil
		}
	}
	l.mu.Unlock()
	l.spawnWatch(ctx, t, false)
	return nil
}

// clearBackoff 退避记账清除（活行在/新事件路径——mu 保护）。
func (l *Loop) clearBackoff(key string) {
	l.mu.Lock()
	delete(l.backoff, key)
	l.mu.Unlock()
}

// CoordinateKey 坐标四参的进程内键（\x00 分隔防拼串歧义；在途面/测试观测面共用）。
func CoordinateKey(t KeeperTarget) string {
	return t.Project + "\x00" + t.Column + "\x00" + t.Session + "\x00" + t.Role
}

// spawnWatch spawn watch 子进程代挂（R3.6 命令行逐字：keeper 自身可执行文件+
// 身份四参+--json+--server/--token 显式顶格）。v0.6-M63 W-A T4（P0-1 路 B）：
// --force 仅限查岗判死分支（tickTarget degraded 传入——语义=查岗证据优先于 ping
// 残值，「永不顶替」收窄为「不顶替查岗为活的哨兵」；force 重建不受命中退避记账
// 约束——输入态天然分离，候裁 e；同 tick 至多一发由 tickTarget 每坐标每 tick 恰
// 一次 spawnWatch+本入口 inFlight 单飞闸+仅 degraded 分支三重闸保证）。异步驻留：
// 子进程驻留不退=接管成功已值守（子进程是唯一注册面，keeper 不经 HTTP 截胡），
// 退出后经 classifyWatchExit 判定；keeper 停机杀整树（R5.3/R5.5 树杀语义，见
// proc.go）。命令行含 token——落日志经脱敏层（R5.7，logger 注入统一
// NewKeeperLogger）。
func (l *Loop) spawnWatch(ctx context.Context, t KeeperTarget, force bool) {
	key := CoordinateKey(t)
	l.mu.Lock()
	if _, busy := l.inFlight[key]; busy {
		l.mu.Unlock() // 同坐标至多一个在途子哨兵（含注册飞行期）
		return
	}
	l.inFlight[key] = struct{}{}
	l.mu.Unlock()

	// P2-2 树收同步面：本函数全路径各计一（spawn 失败即时归还；成功路径由收割
	// goroutine 在 KillTree→Wait→Release 全毕后归还）——Run 停机 wg.Wait 不漏计。
	l.wg.Add(1)

	bin := l.spawnBin
	if bin == "" {
		exe, err := os.Executable()
		if err != nil {
			l.logger.Error("解析 keeper 自身可执行文件失败（本轮放弃挂载）",
				"project", t.Project, "column", t.Column, "err", err)
			l.dropInFlight(key)
			l.wg.Done()
			return
		}
		bin = exe
	}
	// 参数数组直接 spawn（不经 shell 解释）；命令行不含任何消息正文零转义面。
	args := []string{
		"watch",
		"--project", t.Project,
		"--column", t.Column,
		"--session", t.Session,
		"--role", t.Role,
		"--json",
		"--server", l.cfg.Server,
		"--token", l.cfg.Token,
	}
	if force {
		args = append(args, "--force")
	}
	var stdout, stderr bytes.Buffer
	tree, err := startTree(append([]string{bin}, args...), "", nil, &stdout, &stderr)
	if err != nil {
		l.logger.Error("spawn watch 子进程失败（等下轮 tick）",
			"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role, "err", err)
		l.dropInFlight(key)
		l.wg.Done()
		return
	}
	l.logger.Info("watch 子进程已 spawn（同坐标代挂）",
		"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role,
		"pid", tree.Pid(), "cmd", strings.Join(append([]string{bin}, args...), " "))

	go func() {
		defer l.wg.Done() // P2-2 树收同步面：KillTree→Wait→Release 全毕归还（Run 停机等齐）
		waitCh := make(chan procWaitResult, 1)
		go func() {
			code, err := tree.Wait()
			waitCh <- procWaitResult{code: code, err: err}
		}()
		var res procWaitResult
		stopping := false
		select {
		case res = <-waitCh:
		case <-ctx.Done():
			// keeper 停机：终止子进程树后收割（R5.3/R5.5 树杀语义，防孤儿）。
			stopping = true
			_ = tree.KillTree()
			res = <-waitCh
		}
		tree.Release()
		l.dropInFlight(key)
		if stopping {
			l.logger.Info("keeper 停机终止 watch 子进程", "pid", tree.Pid(),
				"project", t.Project, "column", t.Column)
			return
		}
		l.classifyWatchExit(t, res.code, res.err, stdout.String(), stderr.String())
	}()
}

func (l *Loop) dropInFlight(key string) {
	l.mu.Lock()
	delete(l.inFlight, key)
	l.mu.Unlock()
}

// classifyWatchExit watch 子进程退出判定（R3.6 契约表逐格；code=树根退出码，
// waitErr=等待系统面失败——code<0 同源）：
//   - 驻留不退=接管成功已值守（本函数只在退出后进入；驻留期由在途面自然持有）
//   - 退 0 且 stdout 能解析为命中 JSON → 重复命中退避（事件序号 ≤ 该坐标已登记
//     最大事件序号=无新消息，等下轮 tick）或交 handler（T4）
//   - 退 0 且 stdout 非 JSON → 200 横幅（同坐标已有活哨兵）→本轮不持有，等下轮
//   - 退 4 且 stderr 含「现持有者」→值守中被后继顶替（force 接管或 M-67 甲案
//     死行换代）→退让不反击记日志（B4 改述：非 force 换代同走本分支）
//   - 退 4 其余=注册被拒，或值守中哨兵行已不存在（B4 中性改述——原「注册失败
//     （服务端拒绝）」在甲案死行换代形态下标签不准）；退 3/2/1/6 等=其余形态
//     记日志等下轮 tick
//   - 退 5=活哨兵在岗退让（M-53）→零重挂零反击（防退让→秒退→再通知死循环）
//   - 退 7=serve 断线自愈窗耗尽自证退出（M-67 T2c）→Warn 留痕（exit_code+
//     stderr 片段+等下轮 tick 重挂指引）；不即时补挂，等下轮 tick 对无活哨兵
//     坐标自然重挂（对家主形态：管辖态子哨兵断线超窗自愈闭环——与 exit 5 退让
//     的「不重挂」分界：7 后哨兵行不在岗，tick 判死即补）
//   - 任何非新事件结束不即时补挂，等下轮 tick（tick 间隔即天然退避）
//
// v0.6-M63 W-A T4 补 exit 5 观测分支（防退让静默——M-53 退让语义零变化红线：
// 本分支只记日志不重挂不反击，AI 侧单窗单发纪律面不动）。
func (l *Loop) classifyWatchExit(t KeeperTarget, code int, waitErr error, stdout, stderr string) {
	fields := func(extra ...any) []any {
		return append([]any{
			"project", t.Project, "column", t.Column,
			"session", t.Session, "role", t.Role, "exit_code", code,
		}, extra...)
	}
	switch {
	case code == 0:
		hits, ok := parseHitJSON(stdout)
		if !ok {
			l.logger.Info("watch 200 横幅（同坐标已有活哨兵）——本轮不持有，等下轮 tick", fields()...)
			return
		}
		eventSeq := maxHitSeq(hits)
		maxSeq, err := l.st.MaxEventSeqByCoordinate(t.Project, t.Column, t.Session, t.Role)
		if err != nil {
			l.logger.Error("查已登记最大事件序号失败（本轮不触发新回合处理）",
				fields("event_seq", eventSeq, "err", err)...)
			return
		}
		if eventSeq <= maxSeq {
			// 重复命中无新消息（W-C M-66 退避记账）：同 event_seq 第 N 次命中后
			// 值守型 spawn 间隔按退避序列递增（指数 1/2/4/8/16 tick 上限 16，候裁
			// e）——位面=「每 tick 一轮 spawn-注册-命中-退出循环直到 ack --receipt」
			// 的开环收敛；退避期内每 tick 轻查该坐标信箱 pending（tickTarget 既有
			// status 数据零 spawn）异动立即解除。位点预推进否决（未消费先推进=吞信
			// 风险，红线：位点推进只归 ack 零例外）。force 重建不受本记账约束。
			key := CoordinateKey(t)
			l.mu.Lock()
			b := l.backoff[key]
			if b == nil || b.lastSeq != eventSeq {
				b = &spawnBackoff{lastSeq: eventSeq, hits: 0, pendingBase: -1}
			}
			b.hits++
			b.skip = backoffTicks(b.hits)
			l.backoff[key] = b
			l.mu.Unlock()
			l.logger.Info("重复命中无新消息（退避记账）——值守型 spawn 间隔按退避序列递增",
				fields("event_seq", eventSeq, "registered_max", maxSeq,
					"hit_count", b.hits, "skip_ticks", b.skip)...)
			return
		}
		// 新事件（eventSeq > maxSeq）：退避记账清除（不同 event_seq 异动=新值守
		// 周期——E2E 解除锚面）后交 handler。
		l.clearBackoff(CoordinateKey(t))
		if l.handler == nil {
			l.logger.Warn("命中事件无 handler（spawn 链未接入）——本轮不触发新回合处理",
				fields("event_seq", eventSeq)...)
			return
		}
		l.logger.Info("watch 命中事件交接 handler", fields("event_seq", eventSeq)...)
		if err := l.handler(t, hits, eventSeq); err != nil {
			l.logger.Error("命中 handler 执行失败",
				fields("event_seq", eventSeq, "err", err)...)
		}
	case code == 5:
		// exit 5=活哨兵在岗退让（M-53 专属码）——观测分支防退让静默：keeper 侧
		// 只记日志（顶替者已接管，后续 tick 活性查询见活行自然零 spawn），零重挂
		// 零反击——重挂即死循环（退让→秒退→再通知）纪律的 keeper 侧同源遵守。
		l.logger.Info("watch 退让退出（exit 5=活哨兵在岗零动作勿重挂）——不重挂，等下轮 tick", fields()...)
	case code == 7:
		// M-67 T2c：自愈窗耗尽自证退出——子哨兵对 serve 断线重试满窗（默认 10m）
		// 后先落 stderr 语义句再尽力注销、退 7（watch_reconnect.go）；keeper 侧
		// 只记日志不即时补挂（任何非新事件结束等下轮 tick——tick 间隔即天然
		// 退避），下轮 tick 对该无活哨兵坐标值守型 spawn 自然重挂。stderr 片段
		// 留痕供运维册「代挂哨兵退出码→keeper 动作」表对照排障。
		l.logger.Warn("watch 自愈窗耗尽自证退出（exit 7=serve 断线超窗）——等下轮 tick 重挂",
			fields("stderr", truncateDiag(stderr))...)
	case code == 4 && strings.Contains(stderr, "现持有者"):
		// 退让不反击：后继（AI 窗 --force 接管或 M-67 甲案死行换代——重连窗内
		// 行 dead 对 keeper 视同不在岗，非 force 补挂即换代）已接管，keeper 零
		// 重挂动作——后续 tick 活性查询见活行自然零 spawn（顶替者消亡后自动补
		// 回，R3.4）。
		l.logger.Warn("watch 值守中被后继顶替（force 接管或死行换代；现持有者见子进程 stderr）——退让不反击，等下轮 tick",
			fields("stderr", truncateDiag(stderr))...)
	case code == 4:
		// B4 中性改述：原「注册失败（服务端拒绝）」标签在甲案死行换代形态下
		// 不准——本分支现承载注册被拒与值守中哨兵行已不存在（裸 404）两态。
		l.logger.Warn("watch 注册被拒，或值守中哨兵行已不存在——等下轮 tick",
			fields("stderr", truncateDiag(stderr))...)
	case code < 0:
		l.logger.Error("watch 子进程异常退出（非退出码形态）——等下轮 tick",
			fields("err", waitErr)...)
	default:
		l.logger.Warn("watch 子进程退出（其余形态）——等下轮 tick",
			fields("err", waitErr)...)
	}
}

// parseHitJSON stdout 判别法（R3.6）：能解析为命中 JSON（且 hits 非空）=命中事件；
// 否则=200 横幅（非 JSON 文本，不受 --json 影响——watch.go 注册分支直写 stdout）。
// 空 stdout 归横幅路径（不持有等下轮）——watch 命中路径恒输出非空 JSON，空输出
// 既非命中也无从判持有者，保守等下轮。
func parseHitJSON(stdout string) ([]WatchHit, bool) {
	var env struct {
		Hits []WatchHit `json:"hits"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil || len(env.Hits) == 0 {
		return nil, false
	}
	return env.Hits, true
}

// maxHitSeq 命中批次最大消息 seq（幂等键载体，R2.3）。
func maxHitSeq(hits []WatchHit) int64 {
	var m int64
	for _, h := range hits {
		if h.Seq > m {
			m = h.Seq
		}
	}
	return m
}

// statusOverview 哨兵活性判定的响应解析形状（GET /api/v1/status?mode=column）：
// 消费 sessions[].sentinels[]——与注册幂等键（session+column+role）精确对齐，
// 哨兵行逐行携带 alive 标志（dead 行在列，store.SessionSentinel 同形）；
// mailboxes[].sentinel 三态按信箱（栏目×角色）合并，跨会话并箱丢 session 维度，
// 不作判定面。handler_status.go/store.BuildOverview 响应形状子集。
// v0.6-M63 W-A T4 additive 依赖链显式收编（P2：statusOverview 解析结构扩列）：
// pid/hostname/evidence 三键——keeper 查岗判死消费 evidence 计算结果（serve 侧
// 装配面单源，keeper 零 OS 调用零重复实现）；旧 serve 无 evidence 键=空串→
// residual 语义（ping 残值现行为，additive 向后兼容）。
type statusOverview struct {
	Data struct {
		Projects []struct {
			Code string `json:"code"`
			// Mailboxes 信箱段（W-C M-66 退避轻查消费面——同一次 status 响应既有
			// 数据，pending 异动判定零额外请求零 spawn）。
			Mailboxes []struct {
				Role    string `json:"role"`
				Pending int64  `json:"pending"`
			} `json:"mailboxes"`
			Sessions []struct {
				Project   string `json:"project"`
				Column    string `json:"column"`
				Name      string `json:"name"`
				Sentinels []struct {
					ID       int64  `json:"id"`
					Role     string `json:"role"`
					Alive    bool   `json:"alive"`
					Pid      int64  `json:"pid"`
					Hostname string `json:"hostname"`
					Evidence string `json:"evidence"`
				} `json:"sentinels"`
			} `json:"sessions"`
		} `json:"projects"`
	} `json:"data"`
}

// querySentinelAlive 经 HTTP 查询该坐标哨兵行活性与查岗证据（keeper 巡检不直查
// 哨兵表——spec R3.8「每 tick 每坐标一次 status 查询」；HTTP 必经 UA 横切 AC4③+
// 坐标身份四头——b1-T6 实机回写：status 非心跳豁免端点，缺四头=400 missing_header）。
// 判定：project+column+name 匹配的会话条目中存在 role 匹配且 alive=true 的哨兵行=
// 有活哨兵；无行/全 dead=无活哨兵。
// v0.6-M63 W-A T4 返回值扩三态（P0-1 路 B）：degraded=true=查岗判死（evidence=
// degraded：同机 pid 死/复用而 ping 残值仍活）——tickTarget 据此 --force 接管。
// evidence=degraded 且多行并存时取「存在任一 degraded 行」口径（信箱合并最强
// 证据同序：判死证据优先——任一行查岗判死即残值窗内重建，零等待）。
func (l *Loop) querySentinelAlive(ctx context.Context, t KeeperTarget) (alive bool, degraded bool, pending int64, err error) {
	q := url.Values{}
	q.Set("mode", "column")
	q.Set("project", t.Project)
	q.Set("column", t.Column)
	endpoint := strings.TrimSuffix(l.cfg.Server, "/") + "/api/v1/status?" + q.Encode()
	resp, err := doRequestHeaders(ctx, l.httpc, l.cfg.Token, http.MethodGet, endpoint, identityHeaders(t))
	if err != nil {
		return false, false, 0, fmt.Errorf("status 查询失败: %w", err)
	}
	body := readBodyCapped(resp)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return false, false, 0, fmt.Errorf("status 查询 HTTP %d: %s", resp.StatusCode, truncateDiag(string(body)))
	}
	var out statusOverview
	if err := json.Unmarshal(body, &out); err != nil {
		return false, false, 0, fmt.Errorf("status 响应解析失败: %w", err)
	}
	// 信箱 pending（W-C M-66 退避轻查消费面）：匹配 role 的信箱行 pending——
	// 无行=0（无消息无位点=空信箱语义；退避异动基准对拍同口径）。
	for _, p := range out.Data.Projects {
		for _, mb := range p.Mailboxes {
			if mb.Role == t.Role {
				pending = mb.Pending
				break
			}
		}
		if pending > 0 {
			break
		}
	}
	for _, p := range out.Data.Projects {
		for _, s := range p.Sessions {
			if s.Project != t.Project || s.Column != t.Column || s.Name != t.Session {
				continue
			}
			for _, sen := range s.Sentinels {
				if sen.Role != t.Role {
					continue
				}
				if sen.Alive {
					alive = true
					if sen.Evidence == evidenceDegraded {
						degraded = true
					}
				}
			}
		}
	}
	return alive, degraded, pending, nil
}

// evidence 枚举（serve 侧 sentinel_evidence.go 同值面——keeper 侧独立常量不 import
// server 包，wire 值单一来源=装配面注释锚）。
const (
	evidenceVerified = "verified"
	evidenceDegraded = "degraded"
	evidenceResidual = "residual"
)

// managedEntry keeper-managed.json 声明行：坐标四参+落位元数据。数组为唯一写
// 形态（v0.5-b4 数组化）：同 cwd 多 target 合并为一个数组文件，每 tick 全量
// 重写——managed_at/keeper_pid 随重写刷新，语义=最近巡检确认时刻/当前实例
// pid（文件新鲜度兼作 keeper 活性信号）；单对象旧文件由 AI 侧判定文本兼容
// 认读（过渡期），keeper 写侧不再产出单对象。
type managedEntry struct {
	Project   string `json:"project"`
	Column    string `json:"column"`
	Session   string `json:"session"`
	Role      string `json:"role"`
	Cwd       string `json:"cwd"`
	KeeperPID int    `json:"keeper_pid"`
	ManagedAt string `json:"managed_at"`
}

// ensureManagedFiles 每 tick 核坐标清单时对每个涉及的 cwd 落声明文件（R7.2 句①
// 判定面：文件不在=未入管辖，AI 自挂）：同 cwd 多 target 合并为一个数组文件
// （每 tick 全量重写——移出清单的坐标行自然消失），不同 cwd 各落各的。落位
// 失败记日志不阻断巡检——声明面是尽力锚，非巡检前置闸。
func (l *Loop) ensureManagedFiles(ctx context.Context) {
	byCwd := make(map[string][]KeeperTarget)
	var order []string // 按 targets 声明序去重收录 cwd，行序稳定可测
	for _, t := range l.cfg.Targets {
		if _, ok := byCwd[t.Cwd]; !ok {
			order = append(order, t.Cwd)
		}
		byCwd[t.Cwd] = append(byCwd[t.Cwd], t)
	}
	for _, cwd := range order {
		if ctx.Err() != nil {
			return
		}
		if err := l.writeManagedFile(cwd, byCwd[cwd]); err != nil {
			l.logger.Warn("keeper-managed.json 落位失败",
				"cwd", cwd, "targets", len(byCwd[cwd]), "err", err)
		}
	}
}

func (l *Loop) writeManagedFile(cwd string, targets []KeeperTarget) error {
	path := filepath.Join(cwd, ".aiteam", KeeperManagedFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("建 .aiteam 目录失败: %w", err)
	}
	now := time.Now().Format(time.RFC3339)
	entries := make([]managedEntry, 0, len(targets))
	for _, t := range targets {
		entries = append(entries, managedEntry{
			Project:   t.Project,
			Column:    t.Column,
			Session:   t.Session,
			Role:      t.Role,
			Cwd:       t.Cwd,
			KeeperPID: os.Getpid(),
			ManagedAt: now,
		})
	}
	payload, err := json.Marshal(entries)
	if err != nil {
		return fmt.Errorf("序列化声明内容失败: %w", err)
	}
	if err := os.WriteFile(path, append(payload, '\n'), 0o644); err != nil {
		return fmt.Errorf("写声明文件失败: %w", err)
	}
	return nil
}
