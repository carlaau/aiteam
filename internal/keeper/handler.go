// handler.go —— 命中处理链（b1-spec R4.1~R4.4，AC3 排队面+AC4 全链，M-44）：
// HitHandler 实现 T3 交接接口 HitHandlerFunc——命中批次分类登记（基线/撤回/
// 可跑逐消息标类）→队列登记→同坐标串行+跨坐标有界并行的调度起跑。T5 增量：
// 在途回合树登记（trees map）+优雅停机 Shutdown（R5.5 杀树+排空收尾）+调度
// 停机位（停机零新回合）。
//
// 文件分工：执行端 spawn 与结果判定在 spawn.go；进程树归属与树杀在 proc.go
// （proc_windows.go/proc_unix.go 平台面）；轻模板六段组文与消息组文在
// prompt.go；坐标 ID 解析/墓碑查询/位点只读直查在 dbread.go。
//
// 契约要点（spec 锚）：
//   - R4.1 读信=历史接口（禁信箱 poll——惰性位点陷阱），spawn 侧经 fetchMessages；
//   - R4.2 基线取值时点=该坐标 keeper_runs 零登记行（cfg.BaselineSeq 显式覆盖 >
//     历史接口全局最大 seq），此后 LatestBaselineByCoordinate 恢复（重启不重取）；
//     撤回命中（recalled_messages 墓碑）→不拉起；
//   - R2.4 混合批=一条事件行、批内逐消息标类（recalled/baseline/runnable）、
//     可跑子集进 prompt；全批无可跑=MarkKeeperRunSkipped 零 spawn；
//   - R4.3 同坐标强制串行（running map 单飞）+跨坐标 max_concurrent 有界并行
//     （取槽序=坐标清单序 FIFO）+起跑前频控/位点前置过滤；
//   - R5.5 优雅停机=Shutdown（信号面挂钩见 cli/keeper.go）：在途回合杀树+
//     running→queued+wg 排空（st.Close 前调用，退出窗竞态收敛）。
//
// 装配（cli/keeper.go 一行交接，报备面）：hh := NewHitHandler(cfg, st, opts)；
// LoopOpts{Handler: hh.HandleHit}——方法值恰为 HitHandlerFunc 签名。
package keeper

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"sync"

	"aiteam/internal/store"
)

// HandlerOpts 命中处理链构造选项（缺省补全同 LoopOpts 惯例）。
type HandlerOpts struct {
	Context    context.Context // 回合父 ctx（缺省 Background；优雅停机接入位——停机中断面 R5.5 经 ctx.Err 判定）
	HTTPClient *http.Client    // 缺省 keeper 统一客户端（UA 横切见 config.go doRequest）
	Logger     *slog.Logger    // 缺省 slog.Default()
}

// HitHandler 命中处理链：登记分类面（HandleHit）+队列调度面（Dispatch）。
// 状态面=running map（坐标键→在途回合 id）：同坐标单飞闸+跨坐标并发计数闸；
// 树面=trees map（坐标键→在途回合进程树，T5 树杀/停机面）。
type HitHandler struct {
	cfg    *KeeperConfig
	st     *store.Store
	httpc  *http.Client
	logger *slog.Logger
	ctx    context.Context

	mu           sync.Mutex
	running      map[string]int64
	trees        map[string]*ProcTree
	wg           sync.WaitGroup // executeRun 在途计数（Shutdown 排空面；Add 与 running 登记同临界区）
	stopping     bool           // 停机位（R5.5）——dispatch 不再起新回合
	shutdownOnce sync.Once
}

// NewHitHandler 装配命中处理链（依赖缺省补全）。
func NewHitHandler(cfg *KeeperConfig, st *store.Store, opts HandlerOpts) *HitHandler {
	h := &HitHandler{
		cfg:     cfg,
		st:      st,
		httpc:   opts.HTTPClient,
		logger:  opts.Logger,
		ctx:     opts.Context,
		running: map[string]int64{},
		trees:   map[string]*ProcTree{},
	}
	if h.httpc == nil {
		h.httpc = newKeeperHTTPClient()
	}
	if h.logger == nil {
		h.logger = slog.Default()
	}
	if h.ctx == nil {
		h.ctx = context.Background()
	}
	return h
}

// HandleHit 命中事件交接（HitHandlerFunc 形态——方法值直接赋 LoopOpts.Handler）：
// 分类→登记（queued）→无可跑即跳过→唤醒调度。返回 error 交主环记日志（登记
// 行未落=退避闸不放行，下轮 tick 重命中重走本链）；已登记行的读信失败中断重试
// 动线=每 tick 末尾 Dispatch 重新拉起（P1-4，见 Dispatch 注），不再依赖「等下次
// 命中事件」。
func (h *HitHandler) HandleHit(coord KeeperTarget, hits []WatchHit, eventSeq int64) error {
	if len(hits) == 0 || eventSeq <= 0 {
		return nil // 命中摘要为空/事件序非法：无可登记面（防御，主环已闸）
	}
	t, ok := h.targetFor(coord)
	if !ok {
		h.logger.Warn("命中坐标不在管辖清单（D4#9 白名单锚）——不登记不拉起",
			"project", coord.Project, "column", coord.Column,
			"session", coord.Session, "role", coord.Role)
		return nil
	}

	// ① 基线判定（R4.2）：首次接管（零登记行）取值并随本行落表持久化；此后
	//    从登记表恢复（重启不重取）。
	baseline, err := h.resolveBaseline(t)
	if err != nil {
		return fmt.Errorf("基线判定失败: %w", err)
	}

	// ② 批内逐消息分类（R2.4 混合批）：baseline/recalled/runnable。
	classes, runnableCount := h.classifyHits(hits, baseline)

	// ③ 登记 queued（幂等键=坐标四参+event_seq；重复命中由主环退避闸+此处
	//    ErrKeeperRunDuplicate 双保险）。
	run, err := h.st.InsertKeeperRun(store.KeeperRunInput{
		Project:     t.Project,
		ColumnCode:  t.Column,
		Session:     t.Session,
		Role:        t.Role,
		EventSeq:    eventSeq,
		MessageSeqs: classes,
		BaselineSeq: &baseline,
	})
	if errors.Is(err, store.ErrKeeperRunDuplicate) {
		return nil // 同批事件已登记：幂等丢弃
	}
	if err != nil {
		return fmt.Errorf("命中登记失败: %w", err)
	}

	h.logger.Info("命中事件已登记",
		"run_id", run.ID, "event_seq", eventSeq, "baseline", baseline,
		"messages", len(classes), "runnable", runnableCount,
		"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role)

	// ④ 全批无可跑（全基线前/全撤回）=skipped 终态零 spawn（R4.2 留痕候裁）。
	if runnableCount == 0 {
		reason := skipReasonFor(classes)
		if err := h.st.MarkKeeperRunSkipped(run.ID, reason); err != nil {
			return fmt.Errorf("无可跑批次跳过登记失败: %w", err)
		}
		h.logger.Warn("命中批次无可跑消息——登记 skipped 留痕候裁不 spawn",
			"run_id", run.ID, "event_seq", eventSeq, "skipped_reason", reason,
			"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role)
		return nil
	}

	// ⑤ 唤醒调度（排队/起跑）。
	h.dispatch()
	return nil
}

// Dispatch 队列调度手动唤醒位：T5 启动回收（running→queued）后触发续跑消费，
// 常规路径由 HandleHit/finish 自唤；P1-4 起 tick 末尾亦经 LoopOpts.OnTick 唤醒
// （读信失败保持 queued 的行由此重新拉起续跑，tick 间隔即天然退避）——生产装配
// 一行（cli/keeper.go assembleKeeperLoop 接 hh.Dispatch）。
func (h *HitHandler) Dispatch() { h.dispatch() }

// targetFor 坐标四参精确匹配管辖清单（D4#9 白名单锚+BaselineSeq 覆盖值来源）。
func (h *HitHandler) targetFor(coord KeeperTarget) (KeeperTarget, bool) {
	for _, t := range h.cfg.Targets {
		if t.Project == coord.Project && t.Column == coord.Column &&
			t.Session == coord.Session && t.Role == coord.Role {
			return t, true
		}
	}
	return KeeperTarget{}, false
}

// resolveBaseline 基线判定（R4.2）：该坐标 keeper_runs 零登记行=首次接管——
// cfg 显式配置覆盖自动取值（BaselineSeq>0），否则经历史接口取全局最大 seq
// （GET /api/v1/messages?limit=1&order=desc，零写副作用）；已有登记行=经
// LatestBaselineByCoordinate 恢复（基线跨重启持久化，AC4⑤）。
func (h *HitHandler) resolveBaseline(t KeeperTarget) (int64, error) {
	hasAny, err := h.st.HasAnyRunByCoordinate(t.Project, t.Column, t.Session, t.Role)
	if err != nil {
		return 0, fmt.Errorf("查坐标登记存在性失败: %w", err)
	}
	if !hasAny {
		if t.BaselineSeq > 0 {
			return int64(t.BaselineSeq), nil
		}
		return h.fetchGlobalMaxSeq(t)
	}
	b, ok, err := h.st.LatestBaselineByCoordinate(t.Project, t.Column, t.Session, t.Role)
	if err != nil {
		return 0, fmt.Errorf("恢复坐标基线失败: %w", err)
	}
	if ok {
		return *b, nil
	}
	return 0, nil // 防御：有登记行而历史行基线全空（不应发生）——按 0 处理
}

// classifyHits 批内逐消息分类（R2.4 混合批单事件行）：seq ≤ 基线=baseline
// （基线拦截先于撤回判定——存量积压无论是否撤回都不拉起）；墓碑=recalled；
// 其余=runnable。返回按 seq 升序的分类清单与可跑计数（墓碑查询失败 fail-open
// 记日志——spawn 侧历史响应 recalled 标志兜底二次拦截）。
func (h *HitHandler) classifyHits(hits []WatchHit, baseline int64) ([]store.SeqClass, int) {
	seqs := make([]int64, 0, len(hits))
	seen := make(map[int64]struct{}, len(hits))
	for _, hit := range hits {
		if _, dup := seen[hit.Seq]; dup {
			continue
		}
		seen[hit.Seq] = struct{}{}
		seqs = append(seqs, hit.Seq)
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })

	tombs, err := h.tombstonedSeqs(seqs)
	if err != nil {
		h.logger.Warn("墓碑查询失败（fail-open——spawn 侧读信 recalled 标志兜底）", "err", err)
		tombs = map[int64]bool{}
	}

	classes := make([]store.SeqClass, 0, len(seqs))
	runnable := 0
	for _, s := range seqs {
		cls := store.SeqClassRunnable
		switch {
		case s <= baseline:
			cls = store.SeqClassBaseline
		case tombs[s]:
			cls = store.SeqClassRecalled
		default:
			runnable++
		}
		classes = append(classes, store.SeqClass{Seq: s, Class: cls})
	}
	return classes, runnable
}

// skipReasonFor 无可跑批次的 skipped 分类：批内含撤回消息→recalled（更具体的
// 候裁原因优先），否则 baseline。
func skipReasonFor(classes []store.SeqClass) string {
	for _, c := range classes {
		if c.Class == store.SeqClassRecalled {
			return store.KeeperSkippedRecalled
		}
	}
	return store.KeeperSkippedBaseline
}

// dispatch 队列调度：坐标清单序 FIFO 取槽——逐坐标找「无在途回合且有 queued
// 队首」的第一个坐标，全局在途数 < max_concurrent 时起跑（R4.3/R2.6）。单
// goroutine 内出队+在途标记原子（mu 保护），起跑 goroutine 化（回合可达 2h，
// 调度环不阻塞）。循环至无槽可取（每轮启动后容量/状态变化需重扫清单序）。
// 停机面（R5.5）：停机位/ctx 取消后零新回合（wg.Add 与 running 登记同临界区
// ——Shutdown 的 wg.Wait 不漏计，起跑与停机零交叠）。
func (h *HitHandler) dispatch() {
	if h.ctx.Err() != nil {
		return // 停机面：不再起新回合
	}
	for {
		var (
			coord  KeeperTarget
			run    store.KeeperRun
			picked bool
		)
		h.mu.Lock()
		if h.stopping {
			h.mu.Unlock()
			return
		}
		for _, t := range h.cfg.Targets {
			if len(h.running) >= h.cfg.MaxConcurrent {
				break
			}
			key := CoordinateKey(t)
			if _, busy := h.running[key]; busy {
				continue // 同坐标强制串行（含起跑飞行期）
			}
			queued, err := h.st.ListQueuedRunsByCoordinate(t.Project, t.Column, t.Session, t.Role)
			if err != nil {
				h.logger.Warn("查排队回合失败（本坐标本轮跳过）",
					"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role, "err", err)
				continue
			}
			if len(queued) == 0 {
				continue
			}
			h.wg.Add(1) // 与 running 登记同临界区：Shutdown 的 wg.Wait 不漏计
			h.running[key] = queued[0].ID
			coord, run, picked = t, queued[0], true
			break
		}
		h.mu.Unlock()
		if !picked {
			return
		}
		h.logger.Info("回合起跑（队首出队）",
			"run_id", run.ID, "event_seq", run.EventSeq,
			"project", coord.Project, "column", coord.Column,
			"session", coord.Session, "role", coord.Role,
			"in_flight", len(h.running))
		go func() {
			defer h.wg.Done()
			h.executeRun(coord, run)
		}()
	}
}

// Shutdown 优雅停机（R5.5）：置停机位（dispatch 零新回合）→终止全部在途回合
// 进程树（KillTree——executeRun 侧感知停机后 running→queued 重启续跑）→等待
// 全部 executeRun 收尾返回。供调用方在 st.Close 前调用——排空「停机即关库」与
// 在途回合收尾写的退出窗竞态（消除 database is closed 日志噪声，cli/keeper.go
// 装配面消费）。幂等。
func (h *HitHandler) Shutdown() {
	h.shutdownOnce.Do(func() {
		h.mu.Lock()
		h.stopping = true
		trees := make([]*ProcTree, 0, len(h.trees))
		for _, t := range h.trees {
			trees = append(trees, t)
		}
		h.mu.Unlock()
		for _, t := range trees {
			if err := t.KillTree(); err != nil {
				h.logger.Warn("停机杀回合进程树失败", "pid", t.Pid(), "err", err)
			}
		}
		h.wg.Wait()
		h.logger.Info("keeper 优雅停机：在途回合进程树已终止并排空收尾", "trees", len(trees))
	})
}

// setTree 在途回合树登记（executeRun spawn 成功后——Shutdown 杀树面）。
// P2-1 停机与起跑交错：信号落在「dispatch 放行后本登记前」的窗时，本树必不在
// Shutdown 已定的树快照里（快照先于登记完成，快照外树无人杀）——同临界区读停
// 机位，为真立即 KillTree，防 Shutdown 的 wg.Wait 拖到 run 时限（优雅停机失效
// 主害）。登记照常保留（clearTree 收尾面不变）；登记先于 stopping 置位的并发
// 序由快照杀树面覆盖，两序均收敛。
func (h *HitHandler) setTree(key string, t *ProcTree) {
	h.mu.Lock()
	h.trees[key] = t
	stopping := h.stopping
	h.mu.Unlock()
	if stopping {
		h.logger.Warn("停机位已置位——起跑交错窗内的回合进程树立即终止（P2-1）",
			"pid", t.Pid())
		_ = t.KillTree()
	}
}

// clearTree 在途回合树清除（executeRun 收尾）。
func (h *HitHandler) clearTree(key string) {
	h.mu.Lock()
	delete(h.trees, key)
	h.mu.Unlock()
}

// finish 回合收尾出槽；redispatch=false 用于「行保持 queued 等重试」的基础设施
// 中断路径（防 finish→dispatch→再失败的热循环——重试动线=每 tick 末尾 Dispatch
// 重新拉起（P1-4），tick 间隔即天然退避，不再依赖「下次命中事件」）。
func (h *HitHandler) finish(key string, redispatch bool) {
	h.mu.Lock()
	delete(h.running, key)
	h.mu.Unlock()
	if redispatch {
		h.dispatch()
	}
}
