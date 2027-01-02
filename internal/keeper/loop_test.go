package keeper

// loop_test.go —— keeper 常驻主环测试（b1-spec R3/AC3+AC7，M-44）。
//
// 桩哨兵机制（TDD 桩化，E2E 归 T7）：
//   - keeper spawn 的 watch 子进程可执行文件经 LoopOpts.SpawnBin 注入为测试二进制
//     自身（Go re-exec 形态——仓内无先例，自建）；子进程经环境变量
//     AITEAM_KEEPER_STUB 切测试模式，TestMain 分流走桩脚本后即退，绝不真连服务。
//   - 桩模式可控：resident（先向桩服务端注册再长眠不退=驻留值守）/ hit-json
//     （stdout 单行命中 JSON 退 0，seq 经 AITEAM_KEEPER_STUB_HIT_SEQ 控制）/
//     banner（200 横幅文本退 0）/ force-replaced（stderr「现持有者」退 4，并置
//     alive=true 模拟顶替者已接管）/ conn-error（stderr 连接错误退 4）/ exit3。
//   - 桩服务端（httptest）模拟哨兵注册（POST /api/v1/sentinels 置活+记时点）、
//     status 活性查询（GET /api/v1/status 按 alive 表组装，记查询时点与 UA）、
//     ping/栏目（配置校验链）；另开 /_test/* 观测口——桩子进程启动即上报
//     spawned（带命令行全文与 pid，keeper 侧 spawn 计数与 R3.6 命令行契约断言面）、
//     测试直操控 alive 翻转（哨兵消亡/顶替接管模拟）。
//   - tick 驱动器测试注入：LoopOpts.Interval 注入超长值（ticker 形同虚设，计时窗
//     内计数不受自转干扰）+ LoopOpts.TickNow 手动触发器（buffered，测试逐个发），
//     观测面经桩服务端轮询同步化。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aiteam/internal/store"
)

// 桩进程测试模式环境变量键（子进程继承测试进程 env——t.Setenv 注入后 keeper
// spawn 的桩子进程天然读到，自身 TestMain 分流即桩脚本）。
const (
	stubEnv    = "AITEAM_KEEPER_STUB"
	stubSrvEnv = "AITEAM_KEEPER_STUB_SERVER"
	stubSeqEnv = "AITEAM_KEEPER_STUB_HIT_SEQ"
)

// TestMain 桩分流：测试二进制被 keeper spawn 且带 AITEAM_KEEPER_STUB 时走桩脚本
// （不返回）；正常测试路径 m.Run()。
func TestMain(m *testing.M) {
	if mode := os.Getenv(stubEnv); mode != "" {
		runStubWatch(mode)
	}
	os.Exit(m.Run())
}

// stubIdentity 桩脚本从 watch 命令行解析出的身份四参+连接参数。
type stubIdentity struct {
	project, column, session, role string
	server, token                  string
	hasJSON, hasForce              bool
}

// parseStubIdentity 扫描 args 提取 --xxx 值（flag 位与值分立形态，R3.6 命令行契约）。
func parseStubIdentity(args []string) stubIdentity {
	var id stubIdentity
	get := func(name string) string {
		for i, a := range args {
			if a == "--"+name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	id.project, id.column = get("project"), get("column")
	id.session, id.role = get("session"), get("role")
	id.server, id.token = get("server"), get("token")
	for _, a := range args {
		if a == "--json" {
			id.hasJSON = true
		}
		if a == "--force" {
			id.hasForce = true
		}
	}
	return id
}

// stubHTTPClient 桩脚本上报/注册用短超时客户端（失败尽力不阻塞模式行为）。
func stubHTTPClient() *http.Client { return &http.Client{Timeout: 2 * time.Second} }

// runStubWatch 桩 watch 行为脚本（TestMain 分流落点，不返回）：
//  1. 尽力上报 spawn（/_test/spawned——keeper 侧 spawn 计数与命令行契约观测面）；
//  2. 按模式执行后退出。resident 模式先经注册端点置活（子进程是唯一注册面——
//     keeper 不经 HTTP 截胡的契约在桩形态下同样成立）再长眠等 keeper 停机杀。
func runStubWatch(mode string) {
	var id stubIdentity
	if len(os.Args) > 1 {
		id = parseStubIdentity(os.Args[2:])
	}
	srv := os.Getenv(stubSrvEnv)
	c := stubHTTPClient()
	if srv != "" {
		reportSpawn(c, srv, id)
	}
	switch mode {
	case "resident":
		if srv != "" {
			registerSentinelStub(c, srv, id)
		}
		time.Sleep(10 * time.Minute) // 驻留不退：等 keeper 停机杀树（本桩无清理面）
		os.Exit(0)
	case "hit-json":
		seq := int64(5)
		if v := os.Getenv(stubSeqEnv); v != "" {
			if p, err := strconv.ParseInt(v, 10, 64); err == nil {
				seq = p
			}
		}
		fmt.Printf(`{"hits":[{"seq":%d,"level":"block","kind":"direct","target_role":"controller"}]}`+"\n", seq)
		os.Exit(0)
	case "banner":
		// 200 横幅长文案（watch.go :426 形态摘引——非 JSON 文本落 stdout）。
		fmt.Println("已有哨兵值班中（持有者=other，最后 ping 1s 前）——若为残留孤儿可 --force 接管；若你是恢复/接手此会话（压缩续接/窗口重开），直接 --force——旧哨兵的输出通道已随旧宿主失联")
		os.Exit(0)
	case "force-replaced":
		if srv != "" {
			setAliveStub(c, srv, id, true) // 顶替者已注册接管（alive 翻真）
		}
		// 被顶替退位自诊断文案（watch.go M-41 实况形态：含「现持有者」；M-67 B4
		// 改述后尾句=force 接管或死行换代双态，与生产 watch.go 同步）。
		fmt.Fprintln(os.Stderr, "哨兵已被后续挂载顶替（现持有者=other，最后 ping 1s 前）——本进程退位，已让位给后继哨兵（force 接管或死行换代）")
		os.Exit(4)
	case "conn-error":
		fmt.Fprintln(os.Stderr, `POST "http://127.0.0.1:1/api/v1/sentinels": dial tcp 127.0.0.1:1: connect: connection refused`)
		os.Exit(4)
	case "exit3":
		os.Exit(3)
	case "exit5":
		// v0.6-M63 W-A T4 观测锚：M-53 退让专属码形态（活哨兵在岗退让——
		// keeper 侧 classifyWatchExit 补观测分支的桩面）。
		fmt.Fprintln(os.Stderr, "已有哨兵值班中——本进程退让退出（exit 5=活哨兵在岗零动作勿重挂）")
		os.Exit(5)
	case "exit7":
		// M-67 T2c 观测锚：子哨兵自愈窗耗尽自证退出形态（serve 断线超窗——
		// watch 重连循环窗耗尽退 7+stderr 语义句，keeper 侧补分支的桩面）。
		fmt.Fprintln(os.Stderr, "exit 7=serve 不可用自愈窗耗尽（300s/30 次重试），哨兵已自证退出——已入 keeper 管辖：零动作，keeper 下轮 tick 自动补挂；未管辖坐标：先探活 serve，可达再重挂一次（普通挂；恢复/接手场景照纪律 8、9），不可达勿重挂勿循环")
		os.Exit(7)
	}
	os.Exit(1)
}

// stubPOST 尽力 POST JSON（桩脚本侧；任何失败静默——上报/置活不阻塞模式行为）。
func stubPOST(c *http.Client, url string, headers map[string]string, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
}

// reportSpawn 上报 spawn（pid+命令行全文+身份四参——keeper 侧断言面）。
func reportSpawn(c *http.Client, srv string, id stubIdentity) {
	stubPOST(c, srv+"/_test/spawned", nil, map[string]any{
		"pid":       os.Getpid(),
		"args":      os.Args[1:],
		"bin":       os.Args[0],
		"project":   id.project,
		"column":    id.column,
		"session":   id.session,
		"role":      id.role,
		"has_json":  id.hasJSON,
		"has_force": id.hasForce,
		"server":    id.server,
		"token":     id.token,
	})
}

// registerSentinelStub 注册哨兵置活（子进程唯一注册面模拟）。
func registerSentinelStub(c *http.Client, srv string, id stubIdentity) {
	stubPOST(c, srv+"/api/v1/sentinels", map[string]string{
		"X-Aiteam-Project": id.project,
		"X-Aiteam-Column":  id.column,
		"X-Aiteam-Session": id.session,
		"X-Aiteam-Role":    id.role,
	}, nil)
}

// setAliveStub 桩侧 alive 翻转（顶替接管模拟用）。
func setAliveStub(c *http.Client, srv string, id stubIdentity, alive bool) {
	stubPOST(c, srv+"/_test/setalive", nil, map[string]any{
		"project": id.project, "column": id.column,
		"session": id.session, "role": id.role, "alive": alive,
	})
}

// ─────────────────────────────────────────────────────────────────────────────
// 桩服务端（httptest）
// ─────────────────────────────────────────────────────────────────────────────

// stubSpawnReport /_test/spawned 上报行（keeper spawn 计数与契约断言面）。
type stubSpawnReport struct {
	PID      int      `json:"pid"`
	Args     []string `json:"args"`
	Bin      string   `json:"bin"`
	Project  string   `json:"project"`
	Column   string   `json:"column"`
	Session  string   `json:"session"`
	Role     string   `json:"role"`
	HasJSON  bool     `json:"has_json"`
	HasForce bool     `json:"has_force"`
	Server   string   `json:"server"`
	Token    string   `json:"token"`
}

// stubCoord 桩服务端登记的坐标（status 组装用）。
type stubCoord struct {
	Project, Column, Session, Role string
}

// stubNotify 通报直投记录行（W-A T4 通报观测面）。
type stubNotify struct {
	FromRole string // 发信身份 role 头（判死重建=坐标复用行）
	ToRole   string // target.role（恒 controller——落 controller 格锚）
	Level    string // 恒 important
	Body     string
	IsKeeper bool // UA 横切（aiteam-keeper/ 前缀——通报进程内 POST 面）
}

// stubServer 桩哨兵服务端：哨兵行活性的内存表+观测面（注册时点/status 查询时点
// /UA/spawn 上报）。测试直操控 alive 翻转（消亡/顶替模拟）。
type stubServer struct {
	mu          sync.Mutex
	srv         *httptest.Server
	alive       map[string]bool
	coords      map[string]stubCoord
	regTimes    map[string][]time.Time
	spawns      []stubSpawnReport
	statusTimes []time.Time
	uas         []string
	evidence    map[string]string // v0.6-M63：坐标→evidence（查岗证据操控面）
	pending     map[string]int64  // W-C M-66：坐标→信箱 pending（退避轻查操控面）
	pids        map[string]int64  // 坐标→哨兵行 pid
	hostnames   map[string]string // 坐标→哨兵行 hostname
	notifyLog   []stubNotify      // 通报观测面（POST /api/v1/messages 直投记录）
}

func newStubServer(t *testing.T) *stubServer {
	t.Helper()
	s := &stubServer{
		alive:     map[string]bool{},
		coords:    map[string]stubCoord{},
		regTimes:  map[string][]time.Time{},
		evidence:  map[string]string{},
		pending:   map[string]int64{},
		pids:      map[string]int64{},
		hostnames: map[string]string{},
	}
	mux := http.NewServeMux()

	// POST /api/v1/sentinels：注册置活+记时点（watch 桩子进程唯一注册面）。
	mux.HandleFunc("POST /api/v1/sentinels", func(w http.ResponseWriter, r *http.Request) {
		key := CoordinateKey(KeeperTarget{
			Project: r.Header.Get("X-Aiteam-Project"),
			Column:  r.Header.Get("X-Aiteam-Column"),
			Session: r.Header.Get("X-Aiteam-Session"),
			Role:    r.Header.Get("X-Aiteam-Role"),
		})
		s.mu.Lock()
		s.alive[key] = true
		s.coords[key] = stubCoord{
			Project: r.Header.Get("X-Aiteam-Project"),
			Column:  r.Header.Get("X-Aiteam-Column"),
			Session: r.Header.Get("X-Aiteam-Session"),
			Role:    r.Header.Get("X-Aiteam-Role"),
		}
		s.regTimes[key] = append(s.regTimes[key], time.Now())
		s.mu.Unlock()
		writeStubJSON(w, http.StatusCreated, map[string]any{
			"sentinel_id": 1, "interval_sec": 5,
		})
	})

	// GET /api/v1/status?mode=column&project&column：按 alive 表组装
	// sessions[].sentinels[]（alive bool 逐行携带，与 store.SessionSentinel 同形；
	// 无行坐标不出条目——「无行/全 dead/活」三态经表自然表达）。记查询时点+UA。
	mux.HandleFunc("GET /api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		project, column := r.URL.Query().Get("project"), r.URL.Query().Get("column")
		s.mu.Lock()
		s.statusTimes = append(s.statusTimes, time.Now())
		s.uas = append(s.uas, r.UserAgent())
		type sessOut struct {
			Project   string           `json:"project"`
			Column    string           `json:"column"`
			Name      string           `json:"name"`
			Sentinels []map[string]any `json:"sentinels"`
		}
		var sessions []sessOut
		for key, c := range s.coords {
			if c.Project != project || c.Column != column {
				continue
			}
			sen := map[string]any{"id": 1, "role": c.Role, "alive": s.alive[key]}
			if ev, ok := s.evidence[key]; ok {
				sen["evidence"] = ev
				sen["pid"] = s.pids[key]
				sen["hostname"] = s.hostnames[key]
			}
			sessions = append(sessions, sessOut{
				Project: c.Project, Column: c.Column, Name: c.Session,
				Sentinels: []map[string]any{sen},
			})
		}
		mailboxes := []map[string]any{}
		for key, c := range s.coords {
			if c.Project != project || c.Column != column {
				continue
			}
			mailboxes = append(mailboxes, map[string]any{"role": c.Role, "pending": s.pending[key]})
		}
		s.mu.Unlock()
		writeStubJSON(w, http.StatusOK, map[string]any{
			"data": map[string]any{
				"projects": []map[string]any{{
					"code":      project,
					"columns":   []map[string]any{{"code": column}},
					"mailboxes": mailboxes,
					"sessions":  sessions,
				}},
			},
		})
	})

	// GET /api/v1/ping：探活（ValidateAgainstServer 链）。
	mux.HandleFunc("GET /api/v1/ping", func(w http.ResponseWriter, _ *http.Request) {
		writeStubJSON(w, http.StatusOK, map[string]any{})
	})

	// GET /api/v1/projects/{code}/columns：栏目实存（ValidateAgainstServer 链；
	// 测试坐标固定 col1/col2 两栏目）。
	mux.HandleFunc("GET /api/v1/projects/", func(w http.ResponseWriter, _ *http.Request) {
		writeStubJSON(w, http.StatusOK, map[string]any{
			"data": map[string]any{
				"columns": []map[string]any{{"code": "col1"}, {"code": "col2"}},
			},
		})
	})

	// POST /_test/spawned：桩子进程上报（spawn 计数+命令行契约观测面）。
	mux.HandleFunc("POST /_test/spawned", func(w http.ResponseWriter, r *http.Request) {
		var rep stubSpawnReport
		_ = json.NewDecoder(r.Body).Decode(&rep)
		s.mu.Lock()
		s.spawns = append(s.spawns, rep)
		s.mu.Unlock()
		writeStubJSON(w, http.StatusOK, map[string]any{})
	})

	// POST /api/v1/messages：通报观测口（W-A T4 通报面——keeper 直投记录面，
	// 与生产 send 端点同形不同源：桩侧只记录不落库）。
	mux.HandleFunc("POST /api/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Target struct {
				Kind   string `json:"kind"`
				Column string `json:"column"`
				Role   string `json:"role"`
			} `json:"target"`
			Level string `json:"level"`
			Body  string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		s.mu.Lock()
		s.notifyLog = append(s.notifyLog, stubNotify{
			FromRole: r.Header.Get("X-Aiteam-Role"),
			ToRole:   b.Target.Role,
			Level:    b.Level,
			Body:     b.Body,
			IsKeeper: strings.HasPrefix(r.UserAgent(), "aiteam-keeper/"),
		})
		s.mu.Unlock()
		writeStubJSON(w, http.StatusCreated, map[string]any{"seq": 1})
	})

	// POST /_test/setpending：测试直操控信箱 pending（W-C M-66 退避轻查异动面）。
	mux.HandleFunc("POST /_test/setpending", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Project, Column, Session, Role string
			Pending                        int64
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		key := CoordinateKey(KeeperTarget{
			Project: b.Project, Column: b.Column, Session: b.Session, Role: b.Role,
		})
		s.mu.Lock()
		s.pending[key] = b.Pending
		s.coords[key] = stubCoord{
			Project: b.Project, Column: b.Column, Session: b.Session, Role: b.Role,
		}
		s.mu.Unlock()
		writeStubJSON(w, http.StatusOK, map[string]any{})
	})

	// POST /_test/setevidence：测试直操控查岗证据三元组（evidence/pid/hostname——
	// W-A T4 判死分支的桩面）。
	mux.HandleFunc("POST /_test/setevidence", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Project, Column, Session, Role string
			Evidence                       string `json:"evidence"`
			Pid                            int64  `json:"pid"`
			Hostname                       string `json:"hostname"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		key := CoordinateKey(KeeperTarget{
			Project: b.Project, Column: b.Column, Session: b.Session, Role: b.Role,
		})
		s.mu.Lock()
		s.evidence[key] = b.Evidence
		s.pids[key] = b.Pid
		s.hostnames[key] = b.Hostname
		if _, ok := s.alive[key]; !ok {
			s.alive[key] = true
		}
		s.coords[key] = stubCoord{
			Project: b.Project, Column: b.Column, Session: b.Session, Role: b.Role,
		}
		s.mu.Unlock()
		writeStubJSON(w, http.StatusOK, map[string]any{})
	})

	// POST /_test/setalive：测试直操控 alive 翻转（消亡/顶替接管模拟）。
	mux.HandleFunc("POST /_test/setalive", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Project, Column, Session, Role string
			Alive                          bool
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		key := CoordinateKey(KeeperTarget{
			Project: b.Project, Column: b.Column, Session: b.Session, Role: b.Role,
		})
		s.mu.Lock()
		s.alive[key] = b.Alive
		s.coords[key] = stubCoord{
			Project: b.Project, Column: b.Column, Session: b.Session, Role: b.Role,
		}
		s.mu.Unlock()
		writeStubJSON(w, http.StatusOK, map[string]any{})
	})

	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

func writeStubJSON(w http.ResponseWriter, status int, v any) {
	b, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func (s *stubServer) spawnCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.spawns)
}

func (s *stubServer) spawnReports() []stubSpawnReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]stubSpawnReport{}, s.spawns...)
}

func (s *stubServer) regCount(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.regTimes[key])
}

// firstRegTime 坐标首次注册时点（时序断言面）。
func (s *stubServer) firstRegTime(key string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ts := s.regTimes[key]
	if len(ts) == 0 {
		return time.Time{}, false
	}
	return ts[0], true
}

func (s *stubServer) statusQueries() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.statusTimes)
}

// statusTime 第 i 次（0 起）status 查询时点。
func (s *stubServer) statusTime(i int) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= len(s.statusTimes) {
		return time.Time{}, false
	}
	return s.statusTimes[i], true
}

func (s *stubServer) uasAll() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.uas...)
}

// setPending 信箱 pending 操控（W-C M-66 退避轻查异动面 helper）。
func (s *stubServer) setPending(project, column, session, role string, pending int64) {
	key := CoordinateKey(KeeperTarget{Project: project, Column: column, Session: session, Role: role})
	s.mu.Lock()
	s.pending[key] = pending
	s.coords[key] = stubCoord{Project: project, Column: column, Session: session, Role: role}
	s.mu.Unlock()
}

// setEvidence 查岗证据三元组操控（W-A T4 判死分支桩面 helper）。
func (s *stubServer) setEvidence(project, column, session, role, evidence string, pid int64, hostname string) {
	key := CoordinateKey(KeeperTarget{Project: project, Column: column, Session: session, Role: role})
	s.mu.Lock()
	s.evidence[key] = evidence
	s.pids[key] = pid
	s.hostnames[key] = hostname
	s.alive[key] = true
	s.coords[key] = stubCoord{Project: project, Column: column, Session: session, Role: role}
	s.mu.Unlock()
}

// notifies 通报直投记录快照（观测面）。
func (s *stubServer) notifies() []stubNotify {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]stubNotify{}, s.notifyLog...)
}

func (s *stubServer) setAlive(project, column, session, role string, alive bool) {
	key := CoordinateKey(KeeperTarget{
		Project: project, Column: column, Session: session, Role: role,
	})
	s.mu.Lock()
	s.alive[key] = alive
	s.coords[key] = stubCoord{
		Project: project, Column: column, Session: session, Role: role,
	}
	s.mu.Unlock()
}

// dump 诊断快照（alive 表/坐标表/status 查询数）。
func (s *stubServer) dump() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("alive=%v coords=%v statusQueries=%d", s.alive, s.coords, len(s.statusTimes))
}

// ─────────────────────────────────────────────────────────────────────────────
// 测试环境组装
// ─────────────────────────────────────────────────────────────────────────────

// hitCall 命中事件交接记录（桩 handler 断言面：调用时序与退避行为）。
type hitCall struct {
	Coord    KeeperTarget
	Hits     []WatchHit
	EventSeq int64
}

// syncBuffer 带锁日志缓冲：keeper 收割判定日志经 slog handler 在多个 goroutine
// 并发写入，测试 goroutine 无锁读（String/count）——bytes.Buffer 裸用是 data
// race，底座必须自带互斥。count 子串出现次数=收割完成同步点的观测面（见各测试
// 「收割同步点」注）。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) count(sub string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.buf.String(), sub)
}

// testEnv 单测试环境：桩服务端+temp 库+Loop（goroutine 运行）+观测面。
type testEnv struct {
	cfg          *KeeperConfig
	st           *store.Store
	stub         *stubServer
	loop         *Loop
	logBuf       *syncBuffer
	ticks        chan struct{}
	ctx          context.Context
	cancel       context.CancelFunc
	hits         func() []hitCall
	coordKey     string
	cwd          string
	spawnReports func() []stubSpawnReport
}

// testEnvOpts 测试环境参数：桩模式/命中 handler/多坐标/预登记行（重复命中退避
// 测试的 MaxEventSeqByCoordinate 前置——登记须发生在 keeper 起环收割判定之前）/
// 起环前置活（「有活哨兵零动作」测试用——keeper 启动即首 tick，起环后置活会先
// 产生一次 spawn）。noRun=true=装配不自动起环（v0.6 W-A force 测试：残值形态
// 置位须先于首 tick 的时序面——测试手工 Run）。
type testEnvOpts struct {
	mode        string
	handler     HitHandlerFunc
	targets     []KeeperTarget
	preRegister []store.KeeperRunInput
	preAlive    bool
	noRun       bool
}

func newTestEnv(t *testing.T, opts testEnvOpts) *testEnv {
	t.Helper()
	stub := newStubServer(t)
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
		targets = []KeeperTarget{{
			Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x", Cwd: cwd,
		}}
	}
	cfg := &KeeperConfig{
		Targets:         targets,
		DBPath:          dbPath,
		Server:          stub.srv.URL,
		Token:           "test-token",
		CommandTemplate: "exec --message {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}}",
		IntervalSeconds: DefaultIntervalSeconds, RunTimeoutSeconds: DefaultRunTimeoutSeconds,
		MaxConcurrent: DefaultMaxConcurrent, MaxRunsPerHour: DefaultMaxRunsPerHour,
		EnvAllowlist: DefaultEnvAllowlist(),
	}

	// 预登记行（重复命中退避测试：MaxEventSeqByCoordinate 判定前置）。
	for _, in := range opts.preRegister {
		if _, err := st.InsertKeeperRun(in); err != nil {
			t.Fatalf("预登记 keeper_runs 行失败: %v", err)
		}
	}
	// 起环前置活（须先于首 tick——keeper 启动即巡检）。
	if opts.preAlive {
		stub.setAlive(targets[0].Project, targets[0].Column, targets[0].Session, targets[0].Role, true)
	}

	// 桩环境（子进程继承）：模式+桩服务端地址。测试二进制自身为 spawn 覆写点。
	t.Setenv(stubEnv, opts.mode)
	t.Setenv(stubSrvEnv, stub.srv.URL)
	bin, err := os.Executable()
	if err != nil {
		t.Fatalf("解析测试二进制路径失败: %v", err)
	}

	logBuf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	// 命中 handler 记录包装（桩 handler 断言面）。
	var hitsMu sync.Mutex
	var hitCalls []hitCall
	userHandler := opts.handler
	recorded := HitHandlerFunc(func(coord KeeperTarget, hits []WatchHit, eventSeq int64) error {
		hitsMu.Lock()
		hitCalls = append(hitCalls, hitCall{Coord: coord, Hits: hits, EventSeq: eventSeq})
		hitsMu.Unlock()
		if userHandler != nil {
			return userHandler(coord, hits, eventSeq)
		}
		return nil
	})

	ticks := make(chan struct{}, 64)
	loop := NewLoop(cfg, st, LoopOpts{
		HTTPClient: stub.srv.Client(),
		Logger:     logger,
		Interval:   time.Hour, // ticker 形同虚设：计时窗计数纯手动 tick 驱动，无自转干扰
		TickNow:    ticks,
		Handler:    recorded,
		SpawnBin:   bin,
	})
	ctx, cancel := context.WithCancel(context.Background())
	// 停机杀树留收割时间：cancel 后 keeper kill 桩子进程（Windows Kill 即刻），
	// 短眠防桩进程泄漏进后续测试。
	t.Cleanup(func() {
		cancel()
		time.Sleep(150 * time.Millisecond)
	})
	if !opts.noRun {
		go func() { _ = loop.Run(ctx) }()
	}

	coordKey := CoordinateKey(targets[0])
	return &testEnv{
		cfg: cfg, st: st, stub: stub, loop: loop, logBuf: logBuf,
		ticks: ticks, ctx: ctx, cancel: cancel,
		hits: func() []hitCall {
			hitsMu.Lock()
			defer hitsMu.Unlock()
			return append([]hitCall{}, hitCalls...)
		},
		coordKey:     coordKey,
		cwd:          cwd,
		spawnReports: stub.spawnReports,
	}
}

// tick 手动触发一轮巡检。
func (e *testEnv) tick() { e.ticks <- struct{}{} }

// waitFor 轮询等待条件成立（超时 Fatal——观测面经桩服务端同步化）。窗口 30s
// （T5 修稳同口径：全仓 go test ./... 并发下其他包测试抢核，观测条件含子进程
// spawn/收割等重操作时 5s 级窗可破；单包秒级快过不受影响）。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待 %s 超时（30s）", what)
}

// ─────────────────────────────────────────────────────────────────────────────
// 主环测试（AC3 断言面逐项）
// ─────────────────────────────────────────────────────────────────────────────

// TestLoopSpawnWhenNoAliveSentinel 断言面①：无活哨兵坐标→spawn watch（桩）+注册
// 请求时点断言（spawn 后至下次 tick 的 status 查询前 alive——AC3 补挂时点机械核），
// 并核 R3.6 命令行契约（禁 --force、--json/--server/--token 显式顶格）与 UA 横切。
func TestLoopSpawnWhenNoAliveSentinel(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{mode: "resident"})

	// 首 tick（启动即巡检）：spawn 桩 watch → 桩子进程注册置活。
	waitFor(t, "首次 spawn", func() bool { return env.stub.spawnCount() == 1 })
	waitFor(t, "桩子进程注册", func() bool { return env.stub.regCount(env.coordKey) == 1 })

	reps := env.stub.spawnReports()
	rep := reps[0]
	wantArgs := []string{
		"watch", "--project", "proj1", "--column", "col1", "--session", "s1",
		"--role", "executor_x", "--json", "--server", env.cfg.Server, "--token", "test-token",
	}
	if !reflect.DeepEqual(rep.Args, wantArgs) {
		t.Fatalf("watch 子进程命令行不符 R3.6 契约:\n got  %q\n want %q", rep.Args, wantArgs)
	}
	if rep.HasForce {
		t.Fatal("watch 子进程命令行含 --force（keeper 永不顶替既有哨兵）")
	}
	if !rep.HasJSON {
		t.Fatal("watch 子进程命令行缺 --json（命中摘要输出面）")
	}
	if rep.Token != "test-token" || rep.Server != env.cfg.Server {
		t.Fatalf("--server/--token 未显式顶格传入: server=%q token=%q", rep.Server, rep.Token)
	}

	// 第 2 tick：status 查询见活行 → 零 spawn。
	env.tick()
	waitFor(t, "第二次 status 查询", func() bool { return env.stub.statusQueries() >= 2 })
	if n := env.stub.spawnCount(); n != 1 {
		t.Fatalf("有活哨兵后第 2 tick 应零 spawn，spawn 计数=%d", n)
	}

	// 时序断言：注册请求（spawn 后）发生在第 2 tick 的 status 查询前
	// （AC3「spawn 后至下一次定时 tick 到点前哨兵行必须 alive」的机械核形态）。
	regAt, ok := env.stub.firstRegTime(env.coordKey)
	if !ok {
		t.Fatal("桩子进程注册时点未记录")
	}
	statusAt, ok := env.stub.statusTime(1)
	if !ok {
		t.Fatal("第 2 次 status 查询时点未记录")
	}
	if !regAt.Before(statusAt) {
		t.Fatalf("注册时点 %v 应早于第 2 tick status 查询时点 %v（spawn 后至下次 tick 前 alive）", regAt, statusAt)
	}

	// UA 横切（AC4③ 基座）：keeper 全部 HTTP 请求带专属 UA。
	for _, ua := range env.stub.uasAll() {
		if ua != UserAgent() {
			t.Fatalf("keeper HTTP 请求 UA 应为 %q，got %q", UserAgent(), ua)
		}
	}
}

// TestLoopZeroSpawnWhenAlive 断言面②：有活哨兵（桩 status 返回活行）→零 spawn。
// 起环前置活（keeper 启动即首 tick——起环后置活会先产生一次非受控 spawn）。
func TestLoopZeroSpawnWhenAlive(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{mode: "resident", preAlive: true})
	waitFor(t, "首次 status 查询", func() bool { return env.stub.statusQueries() >= 1 })

	env.tick()
	waitFor(t, "第二次 status 查询", func() bool { return env.stub.statusQueries() >= 2 })
	env.tick()
	waitFor(t, "第三次 status 查询", func() bool { return env.stub.statusQueries() >= 3 })

	if n := env.stub.spawnCount(); n != 0 {
		t.Fatalf("有活哨兵坐标应零 spawn（不顶替），spawn 计数=%d", n)
	}
}

// TestLoopBannerRetryNextTick 断言面③：200 横幅（桩 watch 退 0 横幅）→本轮不持有
// +下轮 tick 重试（每 tick 恰一次挂载尝试，命中 handler 零调用）。
//
// 收割同步点纪律（flaky 修复）：「waitFor spawn 计数到位」的观测点=桩进程上报
// spawned，早于 keeper 收割（Wait 返回→dropInFlight）——裸发下一 tick 会落在
// 在途未清窗口被「同坐标至多一个在途」闸正确跳过，而 ticker 无自转、触发源就此
// 耗尽→超时红（负载下调度延迟放大窗口命中率）。故每轮 tick 前先等上一轮收割
// 完成的确定性信号=「不持有」日志计数递增（日志写入在 classify 内、先于其前的
// dropInFlight 之后达成——日志出现即 map 已清，happens-before 成立）。
func TestLoopBannerRetryNextTick(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{mode: "banner"})

	waitFor(t, "首次 spawn（横幅秒退）", func() bool { return env.stub.spawnCount() == 1 })
	if n := len(env.hits()); n != 0 {
		t.Fatalf("200 横幅非命中事件，handler 应零调用，got %d 次", n)
	}
	waitFor(t, "首轮收割同步（不持有日志）", func() bool { return env.logBuf.count("不持有") >= 1 })
	env.tick()
	waitFor(t, "下轮 tick 重试 spawn", func() bool { return env.stub.spawnCount() == 2 })
	waitFor(t, "次轮收割同步（不持有日志）", func() bool { return env.logBuf.count("不持有") >= 2 })
	env.tick()
	waitFor(t, "第三轮 spawn", func() bool { return env.stub.spawnCount() == 3 })

	if env.logBuf.count("不持有") < 2 {
		t.Fatalf("200 横幅路径应逐轮记「本轮不持有」日志，日志: %s", env.logBuf.String())
	}
	if n := len(env.hits()); n != 0 {
		t.Fatalf("横幅路径 handler 应零调用，got %d 次", n)
	}
}

// TestLoopRespawnAfterSentinelDeath 断言面④：哨兵消亡（活→死翻转+驻留进程死）
// →下轮 tick 自动补挂。
func TestLoopRespawnAfterSentinelDeath(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{mode: "resident"})
	waitFor(t, "首次 spawn", func() bool { return env.stub.spawnCount() == 1 })
	waitFor(t, "桩子进程注册", func() bool { return env.stub.regCount(env.coordKey) == 1 })

	// 消亡：驻留进程死（杀桩）+哨兵行失活（alive 翻假）。
	rep := env.stub.spawnReports()[0]
	proc, err := os.FindProcess(rep.PID)
	if err == nil {
		_ = proc.Kill()
	}
	env.stub.setAlive("proj1", "col1", "s1", "executor_x", false)

	// 下轮 tick 自动补挂。收割与 tick 存在设计内竞态窗（kill 后子进程收割
	// dropInFlight 之前，落入窗口的 tick 判定在途忙正确跳过、再下轮收敛补挂
	// ——R3.6「非新事件不即时补挂，等下轮 tick」），故轮询式补发 tick 直至
	// 收敛，断言形态=补挂终会发生而非恰在第几轮。窗口 30s（T5 修稳同口径——
	// 收敛含子进程 spawn/收割重操作，全仓并发抢核下 5s 级窗可破）。
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if env.stub.spawnCount() >= 2 {
			break
		}
		select {
		case env.ticks <- struct{}{}:
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}
	if env.stub.spawnCount() < 2 {
		env.loop.mu.Lock()
		inflight := len(env.loop.inFlight)
		env.loop.mu.Unlock()
		t.Fatalf("消亡后补挂超时；spawn 报告: %+v\nstub 状态: %s\ninFlight 深度: %d\nkeeper 日志:\n%s",
			env.stub.spawnReports(), env.stub.dump(), inflight, env.logBuf.String())
	}
}

// TestLoopYieldWhenForceReplaced 断言面⑤：被顶替退让（退 4 且 stderr 含「现持有者」）
// →记日志零反击（观察窗内零新 spawn+日志含退让记录+handler 零调用）。
func TestLoopYieldWhenForceReplaced(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{mode: "force-replaced"})

	waitFor(t, "首次 spawn（被顶替退 4）", func() bool { return env.stub.spawnCount() == 1 })
	waitFor(t, "退让记日志", func() bool {
		return strings.Contains(env.logBuf.String(), "现持有者")
	})

	// 观察窗：顶替者已接管（桩置 alive=true）→后续 tick 零反击。
	env.tick()
	env.tick()
	env.tick()
	waitFor(t, "观察窗 status 查询", func() bool { return env.stub.statusQueries() >= 4 })

	if n := env.stub.spawnCount(); n != 1 {
		t.Fatalf("退让后观察窗内应零反击（零新 spawn），spawn 计数=%d", n)
	}
	if n := len(env.hits()); n != 0 {
		t.Fatalf("退让路径非命中事件，handler 应零调用，got %d 次", n)
	}
}

// TestLoopDedupBackoff 断言面⑦：重复命中退避——命中序号 ≤ MaxEventSeqByCoordinate
// →桩 handler 零调用；> →桩 handler 收到命中（coord/hits/eventSeq 断言）。
func TestLoopDedupBackoff(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{
		mode: "hit-json",
		preRegister: []store.KeeperRunInput{{
			Project: "proj1", ColumnCode: "col1", Session: "s1", Role: "executor_x",
			EventSeq: 5,
		}},
	})

	// 首 tick：桩命中 seq=5 ≤ 已登记最大 5 → 退避零 handler。
	waitFor(t, "首次 spawn（命中 seq=5 秒退）", func() bool { return env.stub.spawnCount() == 1 })
	waitFor(t, "退避记日志", func() bool {
		return strings.Contains(env.logBuf.String(), "无新消息")
	})
	if n := len(env.hits()); n != 0 {
		t.Fatalf("重复命中（5≤5）应退避零 handler 调用，got %d 次", n)
	}

	// 下轮 tick（v0.6 M-66 退避生效锚）：退避期 skip=1 → 值守型 spawn 跳过
	//（「每 tick 一轮 spawn-注册-命中-退出循环」开环收敛——第二次 spawn 不来）。
	env.tick()
	waitFor(t, "退避期跳过日志", func() bool {
		return strings.Contains(env.logBuf.String(), "退避期")
	})
	time.Sleep(200 * time.Millisecond) // 观测窗：退避期零 spawn（节流锚）
	if n := env.stub.spawnCount(); n != 1 {
		t.Fatalf("退避期应跳过值守型 spawn（M-66 开环收敛锚），实际 spawn=%d", n)
	}
	if n := len(env.hits()); n != 0 {
		t.Fatalf("退避期零 handler 调用，got %d 次", n)
	}

	// tick3：skip 衰减到 0 → 第二次 spawn → 桩命中 seq=5 → 退避加深（hits=2→skip=2）。
	env.tick()
	waitFor(t, "第二次 spawn（skip 衰减完）", func() bool { return env.stub.spawnCount() == 2 })
	waitFor(t, "退避加深日志", func() bool { return env.logBuf.count("无新消息") >= 2 })
	if n := len(env.hits()); n != 0 {
		t.Fatalf("第二次重复命中应仍退避，got %d 次 handler 调用", n)
	}

	// 退避期内信箱 pending 异动（W-C M-66 方案 b 探测语义）→ 立即解除恢复即时
	// spawn → 新事件 seq=6 > 5 → handler 收到命中（coord/hits/eventSeq 断言）。
	t.Setenv(stubSeqEnv, "6")
	env.stub.setPending("proj1", "col1", "s1", "executor_x", 1)
	env.tick()
	waitFor(t, "退避解除即时 spawn（pending 异动锚）", func() bool { return env.stub.spawnCount() == 3 })
	waitFor(t, "新命中 handler 调用", func() bool { return len(env.hits()) == 1 })

	call := env.hits()[0]
	if call.Coord.Project != "proj1" || call.Coord.Column != "col1" ||
		call.Coord.Session != "s1" || call.Coord.Role != "executor_x" {
		t.Fatalf("handler 收到坐标不符: %+v", call.Coord)
	}
	if len(call.Hits) != 1 || call.Hits[0].Seq != 6 {
		t.Fatalf("handler 收到 hits 不符: %+v", call.Hits)
	}
	if call.EventSeq != 6 {
		t.Fatalf("handler 收到 eventSeq 应为批内最大 seq=6，got %d", call.EventSeq)
	}
}

// TestLoopSingleInflightPerCoord 断言面⑧：同坐标至多一个在途子哨兵（含注册飞行
// 期）——驻留子进程在途期间连续多轮 tick 零新增 spawn。
func TestLoopSingleInflightPerCoord(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{mode: "resident"})
	waitFor(t, "首次 spawn", func() bool { return env.stub.spawnCount() == 1 })

	// 驻留期间连发多轮 tick。
	for i := 2; i <= 5; i++ {
		env.tick()
	}
	waitFor(t, "5 轮 status 查询", func() bool { return env.stub.statusQueries() >= 5 })

	if n := env.stub.spawnCount(); n != 1 {
		t.Fatalf("在途子哨兵驻留期间应零新增 spawn（同坐标至多一个在途），spawn 计数=%d", n)
	}
}

// TestLoopMountAttemptsBounded 断言面⑨：回合存续期挂载尝试 ≤ tick 数+1（tick 级
// 探测非热自旋）——秒退桩形态下每 tick 至多一次挂载尝试。
func TestLoopMountAttemptsBounded(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{
		mode: "hit-json",
		preRegister: []store.KeeperRunInput{{
			Project: "proj1", ColumnCode: "col1", Session: "s1", Role: "executor_x",
			EventSeq: 100, // 桩默认 seq=5 恒 ≤100：每 tick 命中退出+退避，不触发新回合
		}},
	})

	// 首 tick（启动即巡检）+4 轮手动 tick。
	waitFor(t, "首次 spawn", func() bool { return env.stub.spawnCount() == 1 })
	for i := 0; i < 4; i++ {
		env.tick()
	}
	waitFor(t, "5 轮 status 查询", func() bool { return env.stub.statusQueries() >= 5 })

	n := env.stub.spawnCount()
	if n > 5 { // tick 数 4+1=5（含启动首 tick）
		t.Fatalf("挂载尝试应 ≤ tick 数+1（5），got %d——疑似热自旋", n)
	}
	if n == 0 {
		t.Fatal("tick 级探测应每 tick 有挂载尝试，spawn 计数=0")
	}
	// 退避面同步核验：handler 恒零调用（seq=5 恒 ≤100）。
	if len(env.hits()) != 0 {
		t.Fatalf("重复命中应恒退避，handler 调用 %d 次", len(env.hits()))
	}
}

// readManagedEntries 读 managed 声明文件并解析为数组行（数组化测试观测面）。
func readManagedEntries(t *testing.T, path string) []managedEntry {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 managed 声明文件失败（%s）: %v", path, err)
	}
	var entries []managedEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		t.Fatalf("managed 声明文件不可解析为数组（%s）: %v\n内容: %s", path, err, b)
	}
	return entries
}

// TestLoopManagedFilesPerCoord 断言面⑩：keeper-managed.json 落位（数组形态：
// 同 cwd 多 target 合并为单文件多行声明、异 cwd 各落各的；每行含坐标四参+元数据）。
func TestLoopManagedFilesPerCoord(t *testing.T) {
	dir := t.TempDir()
	cwd1 := filepath.Join(dir, "ws1")
	cwd2 := filepath.Join(dir, "ws2")
	for _, p := range []string{cwd1, cwd2} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("建工作区目录失败: %v", err)
		}
	}
	env := newTestEnv(t, testEnvOpts{
		mode: "banner", // 秒退形态：多坐标无驻留进程残留
		targets: []KeeperTarget{
			{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x", Cwd: cwd1},
			{Project: "aiteam", Column: "05", Session: "controller-A", Role: "controller", Cwd: cwd1},
			{Project: "proj1", Column: "col2", Session: "s2", Role: "controller", Cwd: cwd2},
		},
	})
	waitFor(t, "首次 status 查询", func() bool { return env.stub.statusQueries() >= 1 })

	for _, tc := range []struct {
		path string
		want []KeeperTarget
	}{
		{filepath.Join(cwd1, ".aiteam", KeeperManagedFile), env.cfg.Targets[:2]},
		{filepath.Join(cwd2, ".aiteam", KeeperManagedFile), env.cfg.Targets[2:]},
	} {
		entries := readManagedEntries(t, tc.path)
		if len(entries) != len(tc.want) {
			t.Fatalf("managed 声明数组行数不符（%s）: got %d want %d\n内容: %v",
				tc.path, len(entries), len(tc.want), entries)
		}
		for i, w := range tc.want {
			e := entries[i]
			if e.Project != w.Project || e.Column != w.Column ||
				e.Session != w.Session || e.Role != w.Role {
				t.Fatalf("managed 声明行 %d 坐标不符（%s）: got %+v want %+v", i, tc.path, e, w)
			}
			if e.ManagedAt == "" || e.KeeperPID == 0 {
				t.Fatalf("managed 声明行 %d 缺落位时刻/pid（%s）: %+v", i, tc.path, e)
			}
		}
	}
}

// TestLoopManagedRewriteOnTargetChange 每 tick 全量重写语义（数组化核心行为）：
// 坐标移出清单后其声明行自然消失——声明文件跟随 keeper.json 收敛，无「已在位
// 不覆写」残留（旧单对象形态缺陷：移出坐标声明永驻=AI 侧误判已管辖）。
func TestLoopManagedRewriteOnTargetChange(t *testing.T) {
	dir := t.TempDir()
	cwd := filepath.Join(dir, "ws1")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatalf("建工作区目录失败: %v", err)
	}
	env := newTestEnv(t, testEnvOpts{
		mode: "banner",
		targets: []KeeperTarget{
			{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x", Cwd: cwd},
			{Project: "aiteam", Column: "05", Session: "controller-A", Role: "controller", Cwd: cwd},
		},
	})
	path := filepath.Join(cwd, ".aiteam", KeeperManagedFile)
	waitFor(t, "首次 status 查询", func() bool { return env.stub.statusQueries() >= 1 })
	waitFor(t, "首版双行声明落位", func() bool {
		return len(readManagedEntriesQuiet(t, path)) == 2
	})

	// 移出第二个坐标（controller-A），手动驱动下一 tick：声明收敛为单行。
	env.cfg.Targets = env.cfg.Targets[:1]
	env.tick()
	waitFor(t, "声明文件收敛为单行", func() bool {
		entries := readManagedEntriesQuiet(t, path)
		return len(entries) == 1 && entries[0].Session == "s1"
	})
}

// readManagedEntriesQuiet waitFor 轮询形态：失败回 nil（不 Fatal——轮询窗内
// 文件可能尚未落位/尚为旧版，Fatal 会误杀正常等待）。
func readManagedEntriesQuiet(t *testing.T, path string) []managedEntry {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var entries []managedEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil
	}
	return entries
}

// TestLoopExit3Logged 断言面⑤补形：其余退出形态（退 3 服务不可达等）记日志等
// 下轮 tick，不即时补挂不 panic。tick 前补首轮收割同步点（同 Test 3 纪律——
// spawn 计数观测点早于 dropInFlight，裸发 tick 会落在在途未清窗口被正确跳过）。
func TestLoopExit3Logged(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{mode: "exit3"})
	waitFor(t, "首次 spawn（退 3）", func() bool { return env.stub.spawnCount() == 1 })
	waitFor(t, "首轮收割同步（其余形态日志）", func() bool { return env.logBuf.count("其余形态") >= 1 })
	env.tick()
	waitFor(t, "下轮 tick 重试", func() bool { return env.stub.spawnCount() == 2 })
	if !strings.Contains(env.logBuf.String(), "exit status 3") {
		t.Fatalf("退 3 形态应记日志留痕，日志: %s", env.logBuf.String())
	}
}

// TestLoopExit7Logged M-67 T2c 断言面：子哨兵自愈窗耗尽自证退出（exit 7）→
// keeper 侧 Warn 留痕（exit_code+stderr 片段+「等下轮 tick 重挂」指引）不即时
// 补挂；下轮 tick 对无活哨兵坐标自然重挂（对家主形态：keeper 管辖态子哨兵
// 断线超窗后的自愈闭环——与 exit 5 退让的「不重挂」分界）。
func TestLoopExit7Logged(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{mode: "exit7"})
	waitFor(t, "首次 spawn（退 7）", func() bool { return env.stub.spawnCount() == 1 })
	waitFor(t, "窗耗尽观测分支日志", func() bool { return env.logBuf.count("自愈窗耗尽") >= 1 })
	log := env.logBuf.String()
	if !strings.Contains(log, "等下轮 tick 重挂") {
		t.Fatalf("exit 7 分支应带「等下轮 tick 重挂」指引，日志: %s", log)
	}
	if !strings.Contains(log, "哨兵已自证退出") {
		t.Fatalf("exit 7 分支应带 stderr 片段留痕（自证退出语义），日志: %s", log)
	}
	if !strings.Contains(log, "exit_code=7") {
		t.Fatalf("退 7 形态应记日志留痕（exit_code 字段），日志: %s", log)
	}
	// 不即时补挂：收割后未 tick 期间 spawn 计数不变（任何非新事件结束不即时补挂，
	// 等 tick 统一探测——tick 间隔即天然退避）。
	if n := env.stub.spawnCount(); n != 1 {
		t.Fatalf("exit 7 收割后即时补挂 spawn 计数=%d，期望 1（等下轮 tick）", n)
	}
	// 下轮 tick：无活哨兵（exit7 桩未注册行）→ 值守型 spawn 重挂。
	env.tick()
	waitFor(t, "下轮 tick 重挂", func() bool { return env.stub.spawnCount() >= 2 })
}

// TestLoopTickEndDispatchRepullsQueuedRun P1-4：读信遇基础设施失败（历史接口一次性
// 500）→行保持 queued（redispatch=false 不再自唤）且无新命中动线（preAlive 灭
// watch 面——退避闸挡重命中的形态由 TestLoopDedupBackoff 覆盖）→下一 tick 末尾
// Dispatch 重新拉起续跑完成。装配面 OnTick: hh.Dispatch 在测试内接线——生产装配
// 一行（cli/keeper.go assembleKeeperLoop，本任务文件面外）。
func TestLoopTickEndDispatchRepullsQueuedRun(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "ok",
		targets:     []KeeperTarget{c},
		preRegister: []store.KeeperRunInput{baselinePreRun(c, 5)},
	})
	// loop 侧桩服务端（status 活性表）：preAlive 置活→tick 活性查询见活零 spawn
	// （本用例隔离 watch 面，tick 纯「活性查询+末尾 Dispatch」）。handler 侧
	// Server=roundServer（历史接口），loop 侧 Server=stubServer（status）——两
	// cfg 同源派生，分面注入各自桩。
	stub := newStubServer(t)
	stub.setAlive(c.Project, c.Column, c.Session, c.Role, true)
	loopCfg := *env.cfg
	loopCfg.Server = stub.srv.URL

	ticks := make(chan struct{}, 16)
	tickDispatched := make(chan struct{}, 8) // 每 tick 末尾 Dispatch 完成信号（同步观测面）
	loop := NewLoop(&loopCfg, env.st, LoopOpts{
		HTTPClient: stub.srv.Client(),
		Logger:     env.h.logger,
		Interval:   time.Hour, // ticker 形同虚设：tick 纯手动驱动（观测确定性）
		TickNow:    ticks,
		Handler:    env.h.HandleHit,
		OnTick: func() { // P1-4 装配面：tick 末尾唤醒调度（生产=cli/keeper.go 一行接 hh.Dispatch）
			env.h.Dispatch()
			tickDispatched <- struct{}{}
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		time.Sleep(50 * time.Millisecond)
	})
	go func() { _ = loop.Run(ctx) }()

	// 收割同步点纪律（b1 同款）：启动即首 tick 的末尾 Dispatch 先消费完（此时
	// 零 queued 行=no-op）——不先同步它，启动 tick 的 Dispatch 会与命中后断言
	// 竞窗（行已被重新拉起转 running，queued 断言失手——实测竞态）。
	<-tickDispatched

	// 命中（seq=6 > 基线 5）→登记 queued→dispatch 起跑→读信一次性 500→保持
	// queued（redispatch=false——失败后无任何自唤动线，红态=行永停 queued）。
	env.srv.seed(roundMsg{Seq: 6, Body: "读信失败重试动线消息"})
	env.srv.failNextMessages(1)
	env.hit(c, 6)
	row := env.lastRunRow(c)
	// 读信失败日志出现=失败分支已走；再等失败回合出槽（running map 清空）——
	// 此后发 tick 才不落「同坐标在途」闸（finish 无日志，出槽以 map 为观测面）。
	waitFor(t, "读信失败留痕", func() bool {
		return strings.Contains(env.logBuf.String(), "历史接口读信失败")
	})
	waitFor(t, "失败回合出槽", func() bool {
		env.h.mu.Lock()
		defer env.h.mu.Unlock()
		return len(env.h.running) == 0
	})
	if got := env.runRowByID(row.ID).State; got != "queued" {
		t.Fatalf("读信失败后行应保持 queued（基础设施中断语义），got %s", got)
	}

	// 下一 tick：末尾 Dispatch 重新拉起→读信成功（注入已解除）→spawn ok 桩→done。
	ticks <- struct{}{}
	row = env.waitForRunState(row.ID, "done")
	if row.FailReason != "" || row.SkippedReason != "" {
		t.Fatalf("续跑完成行不应带失败/跳过分类: fail=%q skip=%q", row.FailReason, row.SkippedReason)
	}
}
