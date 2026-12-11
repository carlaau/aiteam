package keeper

// roundstub_test.go —— T4 命中 spawn 链测试基建（b1-spec R4/AC3+AC4+AC5，M-44）。
//
// 桩执行端机制（Go re-exec）：命令行模板首 token=测试二进制自身（os.Executable），
// 参数形如 `-test.run TestRoundStubEntry -- --mode=<mode> --message {{MESSAGE}} …`。
// 子进程是完整 go test 二进制：TestMain（loop_test.go）先跑——测试进程不给子进程
// 注入 AITEAM_KEEPER_STUB（env allowlist 过滤天然不透传），TestMain 直落 m.Run()
// 仅匹配 TestRoundStubEntry；其经 os.Args 扫描 --mode= 分流桩行为，正常 go test
// 运行（无 --mode=）时 t.Skip。桩 stdout 需要纯净 JSON 的模式以 os.Exit 直出
// （绕过测试框架的 PASS 尾巴——否则整段 stdout json.Unmarshal 必失败）。
//
// 桩模式：ok（合法 JSON stdout+sessionId）/ badjson（非 JSON stdout，parse 失败
// 形态）/ empty（空 stdout）/ nonzero（stderr 输出+退 7）/ sleep（长眠等超时杀）/
// echo（argv/env/prompt 文件快照 JSON 直出——模板实例化与环境注入断言面）/
// gated（等 <prompt 文件>.release 出现再 echo——排队串行断言的时长控制面）。
//
// 历史接口桩（roundServer）：GET /api/v1/messages 区间（since_seq/before_seq/
// limit/order）与 desc 基线取值两形态，消息内存表测试播种（Recalled=true 模拟
// 墓碑行 body 剥空+标记，对齐 QueryHistory 读面）；请求全量记录（UA 横切断言
// AC4③+零信箱路径断言面）。
//
// 回合测试环境（roundEnv）：temp 库+播种项目/栏目/会话（位点解析面）+HitHandler
// 直调（Loop→handler 交接时序已由 loop_test 覆盖，此处命中 handler 单独驱动）。

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aiteam/internal/store"
)

// ─────────────────────────────────────────────────────────────────────────────
// 桩执行端（re-exec 分流入口）
// ─────────────────────────────────────────────────────────────────────────────

// TestRoundStubEntry 回合执行端桩入口（re-exec 形态，见文件头注）。正常 go test
// 运行（os.Args 无 --mode=）时 Skip；桩形态下按模式执行后 os.Exit 直出。
func TestRoundStubEntry(t *testing.T) {
	mode, args := roundStubMode()
	if mode == "" {
		t.Skip("回合执行端桩入口：仅经模板 re-exec（--mode=）形态运行")
	}
	pf := roundArgValue(args, "prompt-file")
	switch mode {
	case "ok":
		fmt.Println(`{"response":"stub 回合完成","sessionId":"stub-cli-session-1"}`)
		os.Exit(0)
	case "badjson":
		fmt.Println("这不是 JSON 输出——parse 失败分类的桩形态")
		os.Exit(0)
	case "empty":
		os.Exit(0) // 空 stdout+退 0：stdout 空分类的桩形态
	case "nonzero":
		fmt.Println("partial stdout（非零退出形态的产物残片）")
		fmt.Fprintln(os.Stderr, "stub 桩失败输出（stderr）")
		os.Exit(7)
	case "sleep":
		time.Sleep(10 * time.Minute) // 长眠：等 keeper 超时杀（测试断言进程消失）
		os.Exit(0)
	case "echo":
		roundStubEcho(args, pf) // 不返回
	case "gated":
		roundStubGated(args, pf) // 不返回
	}
	os.Exit(1) // 未知模式（测试断言该形态不出现）
}

// roundStubMode 从 os.Args 提取桩模式与其后全部参数（直接扫 os.Args 的
// --mode= 元素——不依赖 flag.Args() 的解析时序）。
func roundStubMode() (string, []string) {
	idx := -1
	for i, a := range os.Args {
		if strings.HasPrefix(a, "--mode=") {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", nil
	}
	return strings.TrimPrefix(os.Args[idx], "--mode="), os.Args[idx+1:]
}

// roundArgValue 提取 --<name> <value> 分立形态的参数值（模板按空格拆分后
// 位与值分立，同 parseStubIdentity 形态）。
func roundArgValue(args []string, name string) string {
	for i, a := range args {
		if a == "--"+name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// roundStubEcho echo 模式：argv/env/prompt 文件快照 JSON 直出 stdout。JSON 含
// 合法 response/sessionId 字段——keeper 结果判定按 done 收档，测试从登记行
// Stdout 归档读 echo 快照断言模板实例化与环境注入。
func roundStubEcho(args []string, pf string) {
	envMap := map[string]string{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			envMap[kv[:i]] = kv[i+1:]
		}
	}
	promptBytes := 0
	if b, err := os.ReadFile(pf); err == nil {
		promptBytes = len(b)
	}
	out := struct {
		Response    string            `json:"response"`
		SessionID   string            `json:"sessionId"`
		Args        []string          `json:"args"`
		Env         map[string]string `json:"env"`
		PromptFile  string            `json:"prompt_file"`
		PromptBytes int               `json:"prompt_bytes"`
	}{
		Response: "echo", SessionID: "echo-session",
		Args: args, Env: envMap, PromptFile: pf, PromptBytes: promptBytes,
	}
	enc := json.NewEncoder(os.Stdout)
	_ = enc.Encode(out)
	os.Exit(0)
}

// roundStubGated gated 模式：等 <prompt 文件>.release 出现（测试控制回合结束
// 时点——排队串行/双坐标并行断言的时长控制面），释放后按 echo 形态直出快照
// （argv/env 断言面复用），60s 未释放退 9（测试断言该形态不出现）。
func roundStubGated(args []string, pf string) {
	if pf == "" {
		os.Exit(3)
	}
	release := pf + ".release"
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(release); err == nil {
			roundStubEcho(args, pf) // 释放后按 echo 形态直出（argv/env 断言面复用）
		}
		time.Sleep(20 * time.Millisecond)
	}
	os.Exit(9)
}

// ─────────────────────────────────────────────────────────────────────────────
// 历史接口桩
// ─────────────────────────────────────────────────────────────────────────────

// roundMsg 桩历史消息（测试播种面）。
type roundMsg struct {
	Seq      int64
	Kind     string
	Level    string
	Body     string
	Sender   string // 发送方会话名（sender.session）
	Recalled bool   // 墓碑形态：body 剥空+recalled 标记（对齐 QueryHistory 读面）
}

// roundReq 桩请求记录（UA 横切断言面 AC4③ + 零信箱路径断言面）。
type roundReq struct {
	Method string
	Path   string
	UA     string
	At     time.Time
}

// roundServer 历史接口桩：GET /api/v1/messages 区间（since_seq/before_seq/limit/
// order）与 desc 基线取值两形态+ping；消息内存表+请求全量记录。
// 故障/时序注入位（b3 T3 红绿锚）：failNext=一次性 500（P1-4 读信失败重试动线）、
// holdMessages 挂起门=「dispatch 放行后 setTree 前」交错窗的确定性锚（P2-1）。
type roundServer struct {
	mu   sync.Mutex
	srv  *httptest.Server
	msgs map[int64]roundMsg
	reqs []roundReq
	// failNext 接下来 N 次 /api/v1/messages 请求返回 500（计数归零自动解除——
	// 用例注入一次 500 的单次失败形态）。
	failNext int
	// gateArmed 挂起门开态：/api/v1/messages 请求记录到达后挂起（gateHits 计数=
	// 确定性同步观测面），直至 releaseMessages 关门放行。
	gateArmed bool
	gateOpen  chan struct{}
	gateHits  int
}

func newRoundServer(t *testing.T) *roundServer {
	s := &roundServer{msgs: map[int64]roundMsg{}}
	mux := http.NewServeMux()

	// GET /api/v1/messages：#13 历史接口桩（区间过滤+order/limit 语义对齐
	// handler_messages.go 实况：since 含起点、before 不含、0=不过滤）。
	mux.HandleFunc("GET /api/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.reqs = append(s.reqs, roundReq{Method: r.Method, Path: r.URL.RequestURI(), UA: r.UserAgent(), At: time.Now()})
		// P2-1 挂起门：请求到达已记录（=executeRun 已过 dispatch 停机位检查、停
		// 在读信位——「dispatch 放行后 setTree 前」窗内的确定性锚点），挂起至关门。
		if s.gateArmed {
			s.gateHits++
			open := s.gateOpen
			s.mu.Unlock()
			<-open
			s.mu.Lock()
		}
		// P1-4 故障注入位：一次性 500（注入即解除——单次瞬时失败形态）。
		inject500 := s.failNext > 0
		if inject500 {
			s.failNext--
		}
		all := make([]roundMsg, 0, len(s.msgs))
		for _, m := range s.msgs {
			all = append(all, m)
		}
		s.mu.Unlock()
		if inject500 {
			writeStubJSON(w, http.StatusInternalServerError,
				map[string]any{"error": "injected 500（P1-4 读信失败重试动线红绿锚）"})
			return
		}

		q := r.URL.Query()
		since, _ := strconv.ParseInt(q.Get("since_seq"), 10, 64)
		before, _ := strconv.ParseInt(q.Get("before_seq"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 {
			limit = 50
		}
		if limit > 500 {
			limit = 500
		}
		filtered := make([]roundMsg, 0, len(all))
		for _, m := range all {
			if since > 0 && m.Seq < since {
				continue
			}
			if before > 0 && m.Seq >= before {
				continue
			}
			filtered = append(filtered, m)
		}
		sort.Slice(filtered, func(i, j int) bool {
			if q.Get("order") == "asc" {
				return filtered[i].Seq < filtered[j].Seq
			}
			return filtered[i].Seq > filtered[j].Seq
		})
		if len(filtered) > limit {
			filtered = filtered[:limit]
		}
		type msgRow struct {
			Seq       int64          `json:"seq"`
			Kind      string         `json:"kind"`
			Level     string         `json:"level"`
			Body      string         `json:"body"`
			Sender    map[string]any `json:"sender"`
			Receipt   any            `json:"receipt"`
			CreatedAt string         `json:"created_at"`
			Recalled  bool           `json:"recalled,omitempty"`
		}
		rows := make([]msgRow, 0, len(filtered))
		for _, m := range filtered {
			body := m.Body
			if m.Recalled {
				body = "" // 墓碑行 body 剥空（服务端 SQL 层单点语义）
			}
			rows = append(rows, msgRow{
				Seq: m.Seq, Kind: m.Kind, Level: m.Level, Body: body,
				Sender:    map[string]any{"session": m.Sender, "role": "", "column": ""},
				CreatedAt: "2026-12-11T00:00:00Z", Recalled: m.Recalled,
			})
		}
		writeStubJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"messages": rows}})
	})

	// GET /api/v1/ping：探活（配置校验链形态对齐，测试不强制消费）。
	mux.HandleFunc("GET /api/v1/ping", func(w http.ResponseWriter, _ *http.Request) {
		writeStubJSON(w, http.StatusOK, map[string]any{})
	})

	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// seed 播种桩消息（覆盖同 seq）。
func (s *roundServer) seed(msgs ...roundMsg) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range msgs {
		if m.Kind == "" {
			m.Kind = "direct"
		}
		if m.Level == "" {
			m.Level = "normal"
		}
		if m.Sender == "" {
			m.Sender = "ctl"
		}
		s.msgs[m.Seq] = m
	}
}

// requestLog 请求记录快照。
func (s *roundServer) requestLog() []roundReq {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]roundReq{}, s.reqs...)
}

// descCallCount 基线取值形态（limit=1&order=desc）请求数——AC4⑤「基线不重取」
// 的观测面。
func (s *roundServer) descCallCount() int {
	n := 0
	for _, r := range s.requestLog() {
		if strings.Contains(r.Path, "order=desc") && strings.Contains(r.Path, "limit=1") {
			n++
		}
	}
	return n
}

// mailboxOrPollCalls 信箱接口路径请求数（AC4③：keeper 进程零 mailbox/poll 调用，
// 断言恒 0）。
func (s *roundServer) mailboxOrPollCalls() int {
	n := 0
	for _, r := range s.requestLog() {
		if strings.Contains(r.Path, "/mailbox") || strings.Contains(r.Path, "/poll") {
			n++
		}
	}
	return n
}

// failNextMessages 历史接口故障注入位（P1-4 红绿锚）：接下来 N 次
// /api/v1/messages 请求返回 500，计数归零自动解除。用例形态=注入一次 500（瞬时
// 基础设施失败），续跑请求自然恢复。
func (s *roundServer) failNextMessages(n int) {
	s.mu.Lock()
	s.failNext = n
	s.mu.Unlock()
}

// holdMessages 开历史接口挂起门（P2-1 确定性注入位）：此后 /api/v1/messages 请求
// 在记录到达后挂起（到达=executeRun 已过 dispatch 停机位检查、未及 setTree——
// 交错窗内的确定性锚），直至 releaseMessages 放行。关门态下请求照常通行。
func (s *roundServer) holdMessages() {
	s.mu.Lock()
	s.gateArmed = true
	s.gateOpen = make(chan struct{})
	s.mu.Unlock()
}

// releaseMessages 关历史接口挂起门（已挂起请求与后续请求全部恢复通行）。
func (s *roundServer) releaseMessages() {
	s.mu.Lock()
	if s.gateArmed {
		close(s.gateOpen)
		s.gateArmed = false
	}
	s.mu.Unlock()
}

// heldMessageRequests 挂起门拦到的请求数（确定性同步观测面：≥1=executeRun 已停
// 在「dispatch 放行后 setTree 前」窗内锚点）。
func (s *roundServer) heldMessageRequests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gateHits
}

// ─────────────────────────────────────────────────────────────────────────────
// 回合测试环境
// ─────────────────────────────────────────────────────────────────────────────

// roundEnvOpts 测试环境参数：桩模式/坐标清单/时限/频控上限/预登记行（基线预置
// 面——跳过真实基线取值链的测试用）/白名单追加项/可取消 ctx（P2-1 停机交错用例
// ——生产形态=信号 ctx，停机序 ctx 取消→Shutdown，cli/keeper.go）。
type roundEnvOpts struct {
	mode              string // 空=ok
	targets           []KeeperTarget
	runTimeoutSeconds int
	maxRunsPerHour    int
	preRegister       []store.KeeperRunInput
	extraAllowlist    []string
	providerConfig    string
	cancelableCtx     bool
}

// roundEnv 单测试环境：历史接口桩+temp 库+HitHandler（直调驱动）+观测面。
type roundEnv struct {
	t         *testing.T
	cfg       *KeeperConfig
	st        *store.Store
	srv       *roundServer
	h         *HitHandler
	logBuf    *syncBuffer
	dir       string
	targets   []KeeperTarget
	cancelCtx func() // cancelableCtx=true 时非 nil（停机序驱动位）
}

func newRoundEnv(t *testing.T, opts roundEnvOpts) *roundEnv {
	t.Helper()
	dir := t.TempDir()
	cwd := filepath.Join(dir, "ws1")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatalf("建工作区目录失败: %v", err)
	}
	dbPath := filepath.Join(dir, "data", "aiteam.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatalf("建库目录失败: %v", err)
	}
	if f, err := os.Create(dbPath); err != nil {
		t.Fatalf("预建库文件失败: %v", err)
	} else {
		_ = f.Close()
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("打开 temp 库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	targets := opts.targets
	if len(targets) == 0 {
		targets = []KeeperTarget{{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x", Cwd: cwd}}
	}
	// 播种项目/栏目/会话（坐标→ID 解析面与位点表外键依赖）。
	proj, err := st.CreateProject(store.Project{Code: "proj1", Name: "桩项目"})
	if err != nil {
		t.Fatalf("播种项目失败: %v", err)
	}
	col, err := st.CreateColumn("proj1", store.Column{Code: "col1", Name: "桩栏目"})
	if err != nil {
		t.Fatalf("播种栏目失败: %v", err)
	}
	for _, tg := range targets {
		if _, err := st.UpsertSession(proj.ID, col.ID, tg.Session, tg.Role); err != nil {
			t.Fatalf("播种会话 %s 失败: %v", tg.Session, err)
		}
	}
	// 预登记行（基线预置：HasAnyRun=true→LatestBaseline 读预置值，跳过 desc 取值
	// 链）。登记后即迁 skipped 终态——预置行只作基线锚，不得进调度队列（queued
	// 行会被 dispatch 领跑执行，其批内无可跑 seq 会卡住同坐标队首）。
	for _, in := range opts.preRegister {
		row, err := st.InsertKeeperRun(in)
		if err != nil {
			t.Fatalf("预登记 keeper_runs 行失败: %v", err)
		}
		if err := st.MarkKeeperRunSkipped(row.ID, store.KeeperSkippedBaseline); err != nil {
			t.Fatalf("预登记行迁终态失败 id=%d: %v", row.ID, err)
		}
	}

	srv := newRoundServer(t)
	mode := opts.mode
	if mode == "" {
		mode = "ok"
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatalf("解析测试二进制路径失败: %v", err)
	}
	allowlist := DefaultEnvAllowlist()
	allowlist = append(allowlist, opts.extraAllowlist...)
	cfg := &KeeperConfig{
		Targets:            targets,
		DBPath:             dbPath,
		Server:             srv.srv.URL,
		Token:              "rt-token",
		CommandTemplate:    fmt.Sprintf(`%s -test.run TestRoundStubEntry -- --mode=%s --message {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}}`, bin, mode),
		IntervalSeconds:    DefaultIntervalSeconds,
		MaxConcurrent:      DefaultMaxConcurrent,
		EnvAllowlist:       allowlist,
		ProviderConfigPath: opts.providerConfig,
	}
	if opts.runTimeoutSeconds > 0 {
		cfg.RunTimeoutSeconds = opts.runTimeoutSeconds
	} else {
		cfg.RunTimeoutSeconds = DefaultRunTimeoutSeconds
	}
	if opts.maxRunsPerHour > 0 {
		cfg.MaxRunsPerHour = opts.maxRunsPerHour
	} else {
		cfg.MaxRunsPerHour = DefaultMaxRunsPerHour
	}

	logBuf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	// handler ctx（P2-1）：缺省 Background（零停机面）；cancelableCtx=true 时为
	// 可取消 ctx——停机交错用例按生产序驱动（ctx 取消→Shutdown，cli/keeper.go）。
	handlerCtx := context.Background()
	var cancelCtx func()
	if opts.cancelableCtx {
		handlerCtx, cancelCtx = context.WithCancel(context.Background())
		t.Cleanup(func() { cancelCtx() })
	}
	h := NewHitHandler(cfg, st, HandlerOpts{Context: handlerCtx, HTTPClient: srv.srv.Client(), Logger: logger})

	return &roundEnv{t: t, cfg: cfg, st: st, srv: srv, h: h, logBuf: logBuf, dir: dir, targets: targets, cancelCtx: cancelCtx}
}

// baselinePreRun 基线预置登记行（EventSeq=1 占位、BaselineSeq=baseline）：
// 坐标 HasAnyRun=true→基线经 LatestBaselineByCoordinate 读预置值。
func baselinePreRun(t KeeperTarget, baseline int64) store.KeeperRunInput {
	b := baseline
	return store.KeeperRunInput{
		Project: t.Project, ColumnCode: t.Column, Session: t.Session, Role: t.Role,
		EventSeq: 1, BaselineSeq: &b,
	}
}

// withCwd 为坐标配置临时工作区目录（显式传 targets 的测试用）。
func withCwd(t *testing.T, c KeeperTarget) KeeperTarget {
	t.Helper()
	c.Cwd = mkDir(t, t.TempDir(), "ws")
	return c
}

// mkDir 建目录并返回路径（测试播种面）。
func mkDir(t *testing.T, parent, name string) string {
	t.Helper()
	p := filepath.Join(parent, name)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatalf("建目录 %s 失败: %v", p, err)
	}
	return p
}

// hit 模拟一次命中事件（hits 按 seq 升序、eventSeq=批内最大 seq，形态对齐
// watch --json 命中摘要）。
func (e *roundEnv) hit(coord KeeperTarget, seqs ...int64) {
	e.t.Helper()
	if len(seqs) == 0 {
		e.t.Fatal("hit 需要至少一个 seq")
	}
	max := int64(0)
	hits := make([]WatchHit, 0, len(seqs))
	for _, s := range seqs {
		if s > max {
			max = s
		}
		hits = append(hits, WatchHit{Seq: s, Level: "normal", Kind: "direct", TargetRole: coord.Role})
	}
	if err := e.h.HandleHit(coord, hits, max); err != nil {
		e.t.Fatalf("HandleHit 失败: %v", err)
	}
}

// seedTombstone 直插撤回墓碑（测试 fixture——store 侧 RecallMessageWithAudit 需
// 审计链，测试面直插等价行）。recalled_messages.message_seq FK REFERENCES
// messages(seq)——桩消息只在历史桩服务器的内存表，库内先补最小消息行承载 FK。
func (e *roundEnv) seedTombstone(seq int64) {
	e.t.Helper()
	ids, err := e.h.resolveCoordIDs(e.targets[0])
	if err != nil {
		e.t.Fatalf("解析坐标 ID 失败: %v", err)
	}
	if _, err := e.st.DB.Exec(
		`INSERT OR IGNORE INTO messages (seq, project_id, column_id, kind, target_role,
		   target_session_id, sender_session_id, sender_label, level, body, created_at)
		 VALUES (?, ?, ?, 'direct', ?, 0, 0, 'stub', 'normal', '墓碑承载行', '2026-12-11T00:00:00Z')`,
		seq, ids.projectID, ids.columnID, e.targets[0].Role,
	); err != nil {
		e.t.Fatalf("播种墓碑承载消息 seq=%d 失败: %v", seq, err)
	}
	if _, err := e.st.DB.Exec(
		`INSERT OR IGNORE INTO recalled_messages (message_seq, recalled_by_session, reason, created_at)
		 VALUES (?, 1, 'test-tombstone', '2026-12-11T00:00:00Z')`, seq,
	); err != nil {
		e.t.Fatalf("播种墓碑 seq=%d 失败: %v", seq, err)
	}
}

// seedMailboxPosition 直插信箱位点行（consumer=角色）。
func (e *roundEnv) seedMailboxPosition(role string, position int64) {
	e.t.Helper()
	e.seedPositionRaw(role, position)
}

// seedDialogPosition 直插对话位点行（consumer=chat:session:<id>）。
func (e *roundEnv) seedDialogPosition(sessionID int64, position int64) {
	e.t.Helper()
	e.seedPositionRaw(fmt.Sprintf("chat:session:%d", sessionID), position)
}

func (e *roundEnv) seedPositionRaw(consumer string, position int64) {
	e.t.Helper()
	ids, err := e.h.resolveCoordIDs(e.targets[0])
	if err != nil {
		e.t.Fatalf("解析坐标 ID 失败: %v", err)
	}
	if _, err := e.st.DB.Exec(
		`INSERT INTO ack_positions (project_id, column_id, consumer, position, updated_at)
		 VALUES (?, ?, ?, ?, '2026-12-11T00:00:00Z')
		 ON CONFLICT(column_id, consumer) DO UPDATE SET position = excluded.position`,
		ids.projectID, ids.columnID, consumer, position,
	); err != nil {
		e.t.Fatalf("播种位点 consumer=%s 失败: %v", consumer, err)
	}
}

// coordDataDir 坐标 DATA 目录期望路径（与实现派生式锚定：<db 目录>/keeper/
// <project>/<column>/<session>——实现漂移即红）。
func (e *roundEnv) coordDataDir(t KeeperTarget) string {
	return filepath.Join(e.dir, "data", "keeper", t.Project, t.Column, t.Session)
}

// runRows 坐标全部登记行（按 id 序）。注意：连接池 MaxOpenConns=1（store 写
// 串行化）——外层 rows 迭代期间嵌套查询会自死锁（测试初版实测），故先收全
// id 并关闭 rows，再逐 id 取行。
func (e *roundEnv) runRows(t KeeperTarget) []store.KeeperRun {
	e.t.Helper()
	rows, err := e.st.DB.Query(
		`SELECT id FROM keeper_runs WHERE project = ? AND column_code = ? AND session = ? AND role = ? ORDER BY id`,
		t.Project, t.Column, t.Session, t.Role)
	if err != nil {
		e.t.Fatalf("查登记行失败: %v", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			e.t.Fatalf("扫描登记 id 失败: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		e.t.Fatalf("遍历登记行失败: %v", err)
	}
	_ = rows.Close()
	out := make([]store.KeeperRun, 0, len(ids))
	for _, id := range ids {
		out = append(out, e.runRowByID(id))
	}
	return out
}

// lastRunRow 坐标最新登记行（零行 Fatal——调用方语义要求已登记）。
func (e *roundEnv) lastRunRow(t KeeperTarget) store.KeeperRun {
	e.t.Helper()
	rows := e.runRows(t)
	if len(rows) == 0 {
		e.t.Fatalf("坐标 %s/%s/%s/%s 零登记行", t.Project, t.Column, t.Session, t.Role)
	}
	return rows[len(rows)-1]
}

// runRowByID 按 id 读登记行。
func (e *roundEnv) runRowByID(id int64) store.KeeperRun {
	e.t.Helper()
	r, err := e.st.GetKeeperRunByID(id)
	if err != nil {
		e.t.Fatalf("读登记行 id=%d 失败: %v", id, err)
	}
	return r
}

// waitForRunState 轮询等登记行到目标状态（超时 Fatal 带行快照+日志）。窗口
// 30s（全仓 go test ./... 并发下其他包测试抢核——executeRun 全链含 HTTP 桩读信
// +spawn+收尾落库，重负载下 5s 级窗可破，实测定性后放大；单包秒级快过不受影响）。
func (e *roundEnv) waitForRunState(id int64, state string) store.KeeperRun {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var last store.KeeperRun
	for time.Now().Before(deadline) {
		last = e.runRowByID(id)
		if last.State == state {
			return last
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("等待 run id=%d 到状态 %s 超时；最后 state=%s fail=%q skip=%q\nkeeper 日志:\n%s",
		id, state, last.State, last.FailReason, last.SkippedReason, e.logBuf.String())
	return store.KeeperRun{}
}

// releaseRun 释放 gated 回合（写 <prompt 文件>.release——桩 gated 模式观测点）。
func (e *roundEnv) releaseRun(t KeeperTarget, eventSeq int64) {
	e.t.Helper()
	pf := filepath.Join(e.coordDataDir(t), fmt.Sprintf("prompt-%d.md", eventSeq))
	if err := os.WriteFile(pf+".release", []byte("go"), 0o644); err != nil {
		e.t.Fatalf("写 release 标记失败（%s）: %v", pf+".release", err)
	}
}

// stubEcho echo 快照形状（桩 echo 模式 stdout JSON）。
type stubEcho struct {
	Response    string            `json:"response"`
	SessionID   string            `json:"sessionId"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	PromptFile  string            `json:"prompt_file"`
	PromptBytes int               `json:"prompt_bytes"`
}

// parseEchoPayload 登记行 Stdout 归档的 echo 快照解析（模板实例化与环境注入
// 断言面）。
func parseEchoPayload(t *testing.T, stdout string) stubEcho {
	t.Helper()
	var p stubEcho
	if err := json.Unmarshal([]byte(stdout), &p); err != nil {
		t.Fatalf("echo 快照解析失败: %v\nstdout: %s", err, stdout)
	}
	return p
}

// echoArgValue echo 快照 argv 中 --<name> 的值（位与值分立形态）。
func echoArgValue(p stubEcho, name string) string {
	return roundArgValue(p.Args, name)
}

// echoMessage echo 快照中 --message 的整参数元素（拆分先于替换的断言载体：
// 含空格/引号/换行的正文必须整体落单元素）。
func echoMessage(p stubEcho) string {
	return echoArgValue(p, "message")
}
