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

	mu       sync.Mutex
	inFlight map[string]struct{} // 坐标键→在途子哨兵（spawn 起至收割止，含注册飞行期）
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
	return l
}

// Run 主环运行（阻塞至 ctx 取消——RunKeeper 信号面挂钩此 ctx）：启动即首 tick
// （快速接管，不等首个定时到点），此后定时 tick+手动触发双路。
func (l *Loop) Run(ctx context.Context) error {
	l.logger.Info("keeper 主环启动",
		"interval", l.interval.String(), "targets", len(l.cfg.Targets))
	l.tick(ctx) // 启动即首巡检
	ticker := time.NewTicker(l.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			l.logger.Info("keeper 主环停机")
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
func (l *Loop) tick(ctx context.Context) {
	l.ensureManagedFiles(ctx)
	for _, t := range l.cfg.Targets {
		if ctx.Err() != nil {
			return
		}
		l.tickTarget(ctx, t)
	}
	if l.onTick != nil {
		l.onTick()
	}
}

// tickTarget 单坐标巡检：活性查询（HTTP status，R3.8 每 tick 每坐标恰一次）→
// 无活哨兵才尝试 spawn（「不顶替」；在途单实例闸在 spawnWatch 入口再核一道——
// 注册飞行期 status 尚无行，进程内 map 是该窗口的判定面）。
func (l *Loop) tickTarget(ctx context.Context, t KeeperTarget) {
	alive, err := l.querySentinelAlive(ctx, t)
	if err != nil {
		l.logger.Warn("哨兵活性查询失败（本轮跳过，等下轮 tick）",
			"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role, "err", err)
		return
	}
	if alive {
		return // 有活哨兵（他人值守或本 keeper 在途子哨兵）——不顶替
	}
	l.spawnWatch(ctx, t)
}

// CoordinateKey 坐标四参的进程内键（\x00 分隔防拼串歧义；在途面/测试观测面共用）。
func CoordinateKey(t KeeperTarget) string {
	return t.Project + "\x00" + t.Column + "\x00" + t.Session + "\x00" + t.Role
}

// spawnWatch spawn watch 子进程代挂（R3.6 命令行逐字：keeper 自身可执行文件+
// 身份四参+--json+--server/--token 显式顶格；恒不含 --force——keeper 永不顶替
// 既有哨兵）。异步驻留：子进程驻留不退=接管成功已值守（子进程是唯一注册面，
// keeper 不经 HTTP 截胡），退出后经 classifyWatchExit 判定；keeper 停机杀整树
// （R5.3/R5.5 树杀语义，见 proc.go）。命令行含 token——落日志经脱敏层（R5.7，
// logger 注入统一 NewKeeperLogger）。
func (l *Loop) spawnWatch(ctx context.Context, t KeeperTarget) {
	key := CoordinateKey(t)
	l.mu.Lock()
	if _, busy := l.inFlight[key]; busy {
		l.mu.Unlock() // 同坐标至多一个在途子哨兵（含注册飞行期）
		return
	}
	l.inFlight[key] = struct{}{}
	l.mu.Unlock()

	bin := l.spawnBin
	if bin == "" {
		exe, err := os.Executable()
		if err != nil {
			l.logger.Error("解析 keeper 自身可执行文件失败（本轮放弃挂载）",
				"project", t.Project, "column", t.Column, "err", err)
			l.dropInFlight(key)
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
	var stdout, stderr bytes.Buffer
	tree, err := startTree(append([]string{bin}, args...), "", nil, &stdout, &stderr)
	if err != nil {
		l.logger.Error("spawn watch 子进程失败（等下轮 tick）",
			"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role, "err", err)
		l.dropInFlight(key)
		return
	}
	l.logger.Info("watch 子进程已 spawn（同坐标代挂）",
		"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role,
		"pid", tree.Pid(), "cmd", strings.Join(append([]string{bin}, args...), " "))

	go func() {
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
//   - 退 4 且 stderr 含「现持有者」→值守中被 --force 顶替 →退让不反击记日志
//   - 退 4 其余=注册失败（连接/认证类）；退 3/2/1/6 等=其余形态记日志等下轮 tick
//   - 任何非新事件结束不即时补挂，等下轮 tick（tick 间隔即天然退避）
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
			l.logger.Info("重复命中无新消息（退避）——等下轮 tick",
				fields("event_seq", eventSeq, "registered_max", maxSeq)...)
			return
		}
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
	case code == 4 && strings.Contains(stderr, "现持有者"):
		// 退让不反击：顶替者（AI 窗或另一实例）已接管，keeper 零重挂动作——
		// 后续 tick 活性查询见活行自然零 spawn（顶替者消亡后自动补回，R3.4）。
		l.logger.Warn("watch 值守中被 --force 顶替（现持有者见子进程 stderr）——退让不反击，等下轮 tick",
			fields("stderr", truncateDiag(stderr))...)
	case code == 4:
		l.logger.Warn("watch 注册失败（服务端拒绝）——等下轮 tick",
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
type statusOverview struct {
	Data struct {
		Projects []struct {
			Code     string `json:"code"`
			Sessions []struct {
				Project   string `json:"project"`
				Column    string `json:"column"`
				Name      string `json:"name"`
				Sentinels []struct {
					ID    int64  `json:"id"`
					Role  string `json:"role"`
					Alive bool   `json:"alive"`
				} `json:"sentinels"`
			} `json:"sessions"`
		} `json:"projects"`
	} `json:"data"`
}

// querySentinelAlive 经 HTTP 查询该坐标哨兵行活性（keeper 巡检不直查哨兵表——
// spec R3.8「每 tick 每坐标一次 status 查询」；HTTP 必经 UA 横切 AC4③+坐标身份
// 四头——b1-T6 实机回写：status 非心跳豁免端点，缺四头=400 missing_header）。
// 判定：project+column+name 匹配的会话条目中存在 role 匹配且 alive=true
// 的哨兵行=有活哨兵；无行/全 dead=无活哨兵。
func (l *Loop) querySentinelAlive(ctx context.Context, t KeeperTarget) (bool, error) {
	q := url.Values{}
	q.Set("mode", "column")
	q.Set("project", t.Project)
	q.Set("column", t.Column)
	endpoint := strings.TrimSuffix(l.cfg.Server, "/") + "/api/v1/status?" + q.Encode()
	resp, err := doRequestHeaders(ctx, l.httpc, l.cfg.Token, http.MethodGet, endpoint, identityHeaders(t))
	if err != nil {
		return false, fmt.Errorf("status 查询失败: %w", err)
	}
	body := readBodyCapped(resp)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return false, fmt.Errorf("status 查询 HTTP %d: %s", resp.StatusCode, truncateDiag(string(body)))
	}
	var out statusOverview
	if err := json.Unmarshal(body, &out); err != nil {
		return false, fmt.Errorf("status 响应解析失败: %w", err)
	}
	for _, p := range out.Data.Projects {
		for _, s := range p.Sessions {
			if s.Project != t.Project || s.Column != t.Column || s.Name != t.Session {
				continue
			}
			for _, sen := range s.Sentinels {
				if sen.Role == t.Role && sen.Alive {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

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
