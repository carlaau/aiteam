package cli

import (
	"aiteam/internal/types"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"aiteam/internal/client"
)

// hook 命令族 CLI 测试（v0.5.2 Phase 1 T1，hook 观测层）：zcode 宿主 Stop/
// PostToolUse hook 入口的观测面断言——heartbeat 心跳文件落位（内容 JSON 字段+
// 目录自建+--heartbeat-dir 注入+二次运行覆盖不追加）、stdin 宽松解析（空 stdin/
// 坏 JSON 不炸，session_id 双键形 snake/camel）、哨兵自检替身注入（无哨兵→spawn
// 被调；有哨兵→不调；probe/spawn 出错→降级 exit 0）、action 事件文件追加
// （两行事件两行 JSONL、--tool/--summary 优先级、stdin tool_input 提取截断、
// cwd 取 stdin 优先回退进程 cwd）、四参缺失 exit 2（§4.7 用法错）。
//
// 观测层纪律镜像：除用法错外恒 exit 0（hook 出错宿主默认放行不阻塞回合——
// 任务书背景口径），失败面只落 stderr 一行诊断。
//
// 注入面（hook.go 包级变量，各测试 t.Cleanup 还原）：hookStdin（stdin 源——
// 全部用例显式注入，禁真 stdin 依赖）、sentinelProbeFn/spawnWatchFn（哨兵自检
// 与补挂替身——任务书可测性裁定）。零真实网络：--server 显式给死地址，替身
// 接管查询面；真实现 probeSentinelAlive 单独对 canned httptest 断言解析逻辑。

// hookFakeProbeErr 替身 probe 返回的哨兵查询失败（供降级路径断言 stderr 指认）。
var hookFakeProbeErr = errors.New("哨兵查询面故障（替身注入）")

// hookSpawnCall spawnWatchFn 替身的调用留痕（可测性断言面）。
type hookSpawnCall struct {
	ident  client.Identity
	server string
	token  string
}

// hookInjectStdin 注入 hook 入口 stdin 源（测试结束还原为生产值 os.Stdin）。
func hookInjectStdin(t *testing.T, data string) {
	t.Helper()
	orig := hookStdin
	hookStdin = strings.NewReader(data)
	t.Cleanup(func() { hookStdin = orig })
}

// hookInjectProbe 注入哨兵活性替身（恒返回 alive, err；测试结束还原）。
func hookInjectProbe(t *testing.T, alive bool, err error) {
	t.Helper()
	orig := sentinelProbeFn
	sentinelProbeFn = func(context.Context, *client.Client, client.Identity) (bool, error) {
		return alive, err
	}
	t.Cleanup(func() { sentinelProbeFn = orig })
}

// hookInjectSpawn 注入补挂替身：留痕每次调用并恒返回 err（nil=成功；测试结束还原）。
func hookInjectSpawn(t *testing.T, err error) *[]hookSpawnCall {
	t.Helper()
	calls := &[]hookSpawnCall{}
	orig := spawnWatchFn
	spawnWatchFn = func(ident client.Identity, server, token string) error {
		*calls = append(*calls, hookSpawnCall{ident: ident, server: server, token: token})
		return err
	}
	t.Cleanup(func() { spawnWatchFn = orig })
	return calls
}

// hookIdentityArgs 身份四参+显式死地址 --server（替身接管查询面，零真实网络
// 零 cli.json 链依赖——地址确定性）。
func hookIdentityArgs() []string {
	return append(regIdentityArgs(), "--server", "http://127.0.0.1:1")
}

// hookHeartbeatPath 心跳文件期望落点（<dir>/<project>_<column>_<session>_<role>.json）。
func hookHeartbeatPath(dir string) string {
	return filepath.Join(dir, regAuthProject+"_"+regAuthColumn+"_"+regAuthSession+"_"+regAuthRole+".json")
}

// hookUnmarshalFile 读文件并反序列化为 JSON 对象（字段断言基座）。
func hookUnmarshalFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取产物文件 %s 失败: %v", path, err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("产物文件 %s 非 JSON: %v（原文 %q）", path, err, string(data))
	}
	return m
}

// TestHookHeartbeatWritesFile 心跳文件落位断言（主职）：--heartbeat-dir 注入
// 嵌套不存在目录自动建→文件单行 JSON 五键（timestamp 可解析 RFC3339+身份四参）
// →二次运行覆盖不追加（仍单行）；stdout 零输出。
func TestHookHeartbeatWritesFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "hb") // 目录不存在自动建
	hookInjectStdin(t, "")
	hookInjectProbe(t, true, nil) // 有活哨兵→零补挂（本测不涉 spawn 面）
	calls := hookInjectSpawn(t, nil)

	path := hookHeartbeatPath(dir)
	for run := 1; run <= 2; run++ {
		stdout, _ := runWantCode(t, "heartbeat 写心跳（第 "+strconv.Itoa(run)+" 次）", 0, func() int {
			return RunHookGroup(append([]string{"heartbeat"},
				append(hookIdentityArgs(), "--heartbeat-dir", dir)...))
		})
		if stdout != "" {
			t.Errorf("heartbeat stdout = %q，期望零输出", stdout)
		}
		m := hookUnmarshalFile(t, path)
		if m["project"] != regAuthProject || m["column"] != regAuthColumn ||
			m["session"] != regAuthSession || m["role"] != regAuthRole {
			t.Errorf("心跳文件身份四参 = %v，期望 %s/%s/%s/%s",
				m, regAuthProject, regAuthColumn, regAuthSession, regAuthRole)
		}
		ts, _ := m["timestamp"].(string)
		if _, err := time.Parse(time.RFC3339, ts); err != nil {
			t.Errorf("心跳 timestamp %q 非 RFC3339: %v", ts, err)
		}
	}
	// 覆盖不追加：两行结构（去尾换行）必无 \n。
	data, _ := os.ReadFile(path)
	if strings.Contains(strings.TrimRight(string(data), "\n"), "\n") {
		t.Errorf("心跳文件二次运行后非单行: %q", string(data))
	}
	if len(*calls) != 0 {
		t.Errorf("有活哨兵时 spawn 被调 %d 次，期望 0 次", len(*calls))
	}
}

// TestHookHeartbeatStdinLoose stdin 宽松解析：空 stdin/坏 JSON 不炸（session_id
// 缺席，exit 0 照常落心跳）；有效 JSON 取 session_id——snake 主形态与 camel
// 容错形态双覆盖。
func TestHookHeartbeatStdinLoose(t *testing.T) {
	cases := []struct {
		name      string
		stdin     string
		wantSess  string // 期望 session_id（""=键缺席）
		wantExist bool   // 期望 session_id 键存在与否
	}{
		{"空stdin", "", "", false},
		{"坏JSON", "not-json {{{", "", false},
		{"snake主形态", `{"session_id":"sid-1","cwd":"/tmp/work"}`, "sid-1", true},
		{"camel容错形态", `{"sessionId":"sid-2"}`, "sid-2", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			hookInjectStdin(t, tc.stdin)
			hookInjectProbe(t, true, nil)
			hookInjectSpawn(t, nil)
			runWantCode(t, "heartbeat stdin 宽松", 0, func() int {
				return RunHookGroup(append([]string{"heartbeat"},
					append(hookIdentityArgs(), "--heartbeat-dir", dir)...))
			})
			m := hookUnmarshalFile(t, hookHeartbeatPath(dir))
			sess, ok := m["session_id"]
			if tc.wantExist {
				if !ok || sess != tc.wantSess {
					t.Errorf("session_id = %v（键在=%v），期望 %q", sess, ok, tc.wantSess)
				}
			} else if ok && sess != "" {
				t.Errorf("session_id 键不应有非空值: %v", sess)
			}
		})
	}
}

// TestHookHeartbeatSpawnWhenNoAliveSentinel 哨兵自检替身注入（无哨兵→补挂被调）：
// probe (false,nil) → spawnWatchFn 恰一次，身份四参/服务地址照传；exit 0。
func TestHookHeartbeatSpawnWhenNoAliveSentinel(t *testing.T) {
	hookInjectStdin(t, "")
	hookInjectProbe(t, false, nil)
	calls := hookInjectSpawn(t, nil)
	runWantCode(t, "heartbeat 无哨兵补挂", 0, func() int {
		return RunHookGroup(append([]string{"heartbeat"},
			append(hookIdentityArgs(), "--token", "tok-xyz")...))
	})
	if len(*calls) != 1 {
		t.Fatalf("spawn 调用次数 = %d，期望 1", len(*calls))
	}
	want := client.Identity{Project: regAuthProject, Column: regAuthColumn,
		Session: regAuthSession, Role: regAuthRole}
	if (*calls)[0].ident != want {
		t.Errorf("spawn 身份四参 = %+v，期望 %+v", (*calls)[0].ident, want)
	}
	if (*calls)[0].server != "http://127.0.0.1:1" {
		t.Errorf("spawn server = %q，期望 --server 显式值透传", (*calls)[0].server)
	}
	if (*calls)[0].token != "tok-xyz" {
		t.Errorf("spawn token = %q，期望 --token 显式值透传（watch 子进程认证面，P3-3③）", (*calls)[0].token)
	}
}

// TestHookHeartbeatNoSpawnWhenSentinelAlive 有活哨兵→零动作（补挂不被调，exit 0）。
func TestHookHeartbeatNoSpawnWhenSentinelAlive(t *testing.T) {
	hookInjectStdin(t, "")
	hookInjectProbe(t, true, nil)
	calls := hookInjectSpawn(t, nil)
	runWantCode(t, "heartbeat 有哨兵零动作", 0, func() int {
		return RunHookGroup(append([]string{"heartbeat"}, hookIdentityArgs()...))
	})
	if len(*calls) != 0 {
		t.Errorf("有活哨兵时 spawn 被调 %d 次，期望 0（不顶替）", len(*calls))
	}
}

// TestHookHeartbeatProbeErrorDegrades probe 出错→降级：补挂不被调、stderr 一行
// 诊断、exit 0（尽力而为绝不失败整命令）。
func TestHookHeartbeatProbeErrorDegrades(t *testing.T) {
	hookInjectStdin(t, "")
	hookInjectProbe(t, false, hookFakeProbeErr)
	calls := hookInjectSpawn(t, nil)
	_, stderr := runWantCode(t, "heartbeat probe 出错降级", 0, func() int {
		return RunHookGroup(append([]string{"heartbeat"}, hookIdentityArgs()...))
	})
	if len(*calls) != 0 {
		t.Errorf("probe 出错时 spawn 被调 %d 次，期望 0（跳过补挂）", len(*calls))
	}
	if !strings.Contains(stderr, "哨兵") {
		t.Errorf("stderr 缺哨兵诊断行: %q", stderr)
	}
}

// TestHookHeartbeatSpawnErrorDegrades spawn 失败→降级：stderr 一行诊断、exit 0。
func TestHookHeartbeatSpawnErrorDegrades(t *testing.T) {
	hookInjectStdin(t, "")
	hookInjectProbe(t, false, nil)
	hookInjectSpawn(t, errors.New("spawn 替身失败"))
	_, stderr := runWantCode(t, "heartbeat spawn 失败降级", 0, func() int {
		return RunHookGroup(append([]string{"heartbeat"}, hookIdentityArgs()...))
	})
	if !strings.Contains(stderr, "spawn") {
		t.Errorf("stderr 缺 spawn 诊断行: %q", stderr)
	}
}

// TestHookHeartbeatWriteFailureDegrades 心跳文件写失败→降级：--heartbeat-dir
// 指向普通文件（MkdirAll 必败）→stderr 一行诊断、exit 0（观测层绝不阻塞回合）。
func TestHookHeartbeatWriteFailureDegrades(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "occupied") // 普通文件占位，作目录必败
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("建占位文件失败: %v", err)
	}
	hookInjectStdin(t, "")
	hookInjectProbe(t, true, nil)
	hookInjectSpawn(t, nil)
	_, stderr := runWantCode(t, "heartbeat 写失败降级", 0, func() int {
		return RunHookGroup(append([]string{"heartbeat"},
			append(regIdentityArgs(), "--heartbeat-dir", blocker)...))
	})
	if !strings.Contains(stderr, "心跳") {
		t.Errorf("stderr 缺心跳写失败诊断行: %q", stderr)
	}
}

// TestHookHeartbeatMissingIdentity 四参缺失→exit 2 用法错（§4.7，缺 --role）。
func TestHookHeartbeatMissingIdentity(t *testing.T) {
	hookInjectStdin(t, "")
	hookInjectProbe(t, true, nil)
	hookInjectSpawn(t, nil)
	_, stderr := runWantCode(t, "heartbeat 缺身份四参", 2, func() int {
		return RunHookGroup(append([]string{"heartbeat"},
			"--project", regAuthProject, "--column", regAuthColumn,
			"--session", regAuthSession, "--server", "http://127.0.0.1:1"))
	})
	if !strings.Contains(stderr, "--role") {
		t.Errorf("stderr 未指认缺失 flag --role: %q", stderr)
	}
}

// TestHookWatchArgsForSpawn 补挂命令行构建纯函数断言：watch 子命令+身份四参+
// --json+--server/--token 显式顶格，恒不含 --force（keeper R3.6 永不顶替同款）。
func TestHookWatchArgsForSpawn(t *testing.T) {
	ident := client.Identity{Project: "p1", Column: "c1", Session: "s1", Role: "r1"}
	args := buildWatchArgs(ident, "http://srv:8310", "tok")
	join := strings.Join(args, " ")
	want := "watch --project p1 --column c1 --session s1 --role r1 --json --server http://srv:8310 --token tok"
	if join != want {
		t.Errorf("watch args = %q，期望 %q", join, want)
	}
	if strings.Contains(join, "--force") {
		t.Errorf("watch args 含 --force，违反永不顶替纪律: %q", join)
	}
}

// TestHookProbeSentinelAlive 真实现 probeSentinelAlive 解析断言（canned
// httptest——零 store 夹具，只验 status 载荷→判活循环）：role 匹配且 alive=true
// →true；全 dead/无行→false。
func TestHookProbeSentinelAlive(t *testing.T) {
	canned := func(alive bool) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"projects":[{"code":"` + regAuthProject + `","sessions":[` +
				`{"project":"` + regAuthProject + `","column":"` + regAuthColumn + `","name":"` + regAuthSession + `",` +
				`"sentinels":[{"id":7,"role":"controller","alive":false},{"id":9,"role":"` + regAuthRole + `","alive":` + boolJSON(alive) + `}]}]}]}}`))
		}))
	}
	t.Run("alive真→true", func(t *testing.T) {
		ts := canned(true)
		defer ts.Close()
		c := client.NewClient(ts.URL, "", client.Identity{Project: regAuthProject, Column: regAuthColumn,
			Session: regAuthSession, Role: regAuthRole})
		got, err := probeSentinelAlive(context.Background(), c, c.Identity)
		if err != nil {
			t.Fatalf("probe 报错: %v", err)
		}
		if !got {
			t.Errorf("probe = false，期望 true（role 匹配且 alive）")
		}
	})
	t.Run("全dead→false", func(t *testing.T) {
		ts := canned(false)
		defer ts.Close()
		c := client.NewClient(ts.URL, "", client.Identity{Project: regAuthProject, Column: regAuthColumn,
			Session: regAuthSession, Role: regAuthRole})
		got, err := probeSentinelAlive(context.Background(), c, c.Identity)
		if err != nil {
			t.Fatalf("probe 报错: %v", err)
		}
		if got {
			t.Errorf("probe = true，期望 false（全 dead）")
		}
	})
}

// TestHookGroupDispatch 组级分发：空参数/未知动词→exit 2 用法错（既有组惯例）。
func TestHookGroupDispatch(t *testing.T) {
	runWantCode(t, "hook 空参数", 2, func() int { return RunHookGroup(nil) })
	_, stderr := runWantCode(t, "hook 未知动词", 2, func() int {
		return RunHookGroup([]string{"bogus"})
	})
	if !strings.Contains(stderr, "bogus") {
		t.Errorf("stderr 未指认未知动词: %q", stderr)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// hook action（PostToolUse hook 入口）
// ─────────────────────────────────────────────────────────────────────────────

// hookReadJSONL 读 JSONL 产物逐行反序列化（行数+可解析性一次断言的基座）。
func hookReadJSONL(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取事件文件 %s 失败: %v", path, err)
	}
	trimmed := strings.TrimRight(string(data), "\n")
	if trimmed == "" {
		t.Fatalf("事件文件 %s 为空", path)
	}
	lines := strings.Split(trimmed, "\n")
	out := make([]map[string]any, 0, len(lines))
	for i, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("事件文件 %s 第 %d 行非 JSON: %v（原文 %q）", path, i+1, err, line)
		}
		out = append(out, m)
	}
	return out
}

// TestHookActionAppendsEvents 事件文件追加断言（主职）：两次运行→恰两行两行
// JSONL；--tool/--summary 显式优先；无显式时回退 stdin（tool_name+tool_input.
// command 首行+session_id）；ts 可解析 RFC3339；stdout 零输出。
func TestHookActionAppendsEvents(t *testing.T) {
	dir := t.TempDir()
	buildArgs := func(extra ...string) []string {
		base := append([]string{"action"}, regIdentityArgs()...)
		return append(append(base, "--events-dir", dir), extra...)
	}
	hookInjectStdin(t, "")
	firstArgs := buildArgs("--tool", "Edit", "--summary", "改了文件")
	stdout, _ := runWantCode(t, "action 第一次追加", 0, func() int {
		return RunHookGroup(firstArgs)
	})
	if stdout != "" {
		t.Errorf("action stdout = %q，期望零输出", stdout)
	}
	hookInjectStdin(t, `{"tool_name":"Bash","tool_input":{"command":"go test ./...`+`\n`+`第二行"},"session_id":"s9"}`)
	secondArgs := buildArgs()
	runWantCode(t, "action 第二次追加", 0, func() int {
		return RunHookGroup(secondArgs)
	})
	events := hookReadJSONL(t, filepath.Join(dir, "events.jsonl"))
	if len(events) != 2 {
		t.Fatalf("事件行数 = %d，期望 2（两次运行各一行）", len(events))
	}
	first, second := events[0], events[1]
	if first["tool"] != "Edit" || first["summary"] != "改了文件" {
		t.Errorf("第一行 tool/summary = %v/%v，期望 Edit/改了文件", first["tool"], first["summary"])
	}
	if second["tool"] != "Bash" || second["summary"] != "go test ./..." {
		t.Errorf("第二行 tool/summary = %v/%v，期望 Bash/go test ./...（command 首行）",
			second["tool"], second["summary"])
	}
	if second["session_id"] != "s9" {
		t.Errorf("第二行 session_id = %v，期望 s9", second["session_id"])
	}
	for i, e := range events {
		if e["project"] != regAuthProject || e["column"] != regAuthColumn ||
			e["session"] != regAuthSession || e["role"] != regAuthRole {
			t.Errorf("第 %d 行身份四参 = %v，期望 %s/%s/%s/%s", i+1, e,
				regAuthProject, regAuthColumn, regAuthSession, regAuthRole)
		}
		ts, _ := e["ts"].(string)
		if _, err := time.Parse(time.RFC3339, ts); err != nil {
			t.Errorf("第 %d 行 ts %q 非 RFC3339: %v", i+1, ts, err)
		}
	}
}

// TestHookActionCwdFromStdin 工作区根取 stdin cwd 优先：无 --events-dir，stdin
// {"cwd":<tmp>} → 事件落 <tmp>/.aiteam/events.jsonl（.aiteam 目录自动建）。
func TestHookActionCwdFromStdin(t *testing.T) {
	root := t.TempDir()
	hookInjectStdin(t, `{"cwd":"`+filepath.ToSlash(root)+`"}`)
	runWantCode(t, "action cwd 取 stdin", 0, func() int {
		return RunHookGroup(append([]string{"action"}, regIdentityArgs()...))
	})
	hookReadJSONL(t, filepath.Join(root, ".aiteam", "events.jsonl")) // 落位即过
}

// TestHookActionCwdFallbackProcessCwd 工作区根回退进程 cwd：stdin 无 cwd → 事件
// 落 <进程 cwd>/.aiteam/events.jsonl（chdirForTest 切临时目录防污染包目录）。
func TestHookActionCwdFallbackProcessCwd(t *testing.T) {
	root := t.TempDir()
	chdirForTest(t, root)
	hookInjectStdin(t, "")
	runWantCode(t, "action cwd 回退进程 cwd", 0, func() int {
		return RunHookGroup(append([]string{"action"}, regIdentityArgs()...))
	})
	hookReadJSONL(t, filepath.Join(root, ".aiteam", "events.jsonl"))
}

// TestHookActionSummaryPriorityAndFallback 摘要/工具名取值优先级与回退链：
// --summary/--tool 显式 > stdin 提取（file_path 优先于 command，首行截 200 字符）
// > "unknown"/""；snake/camel 双键形容错。
func TestHookActionSummaryPriorityAndFallback(t *testing.T) {
	cases := []struct {
		name       string
		tool       string // --tool 值（""=不给）
		summary    string // --summary 值（""=不给）
		stdin      string
		wantTool   string
		wantSum    string
		wantSumLen int // >0 时按 rune 数断言（截断面）
	}{
		{"显式summary胜过stdin", "Bash", "显式摘要", `{"tool_input":{"file_path":"a.md"}}`, "Bash", "显式摘要", 0},
		{"file_path提取", "", "", `{"tool_input":{"file_path":"a/b/c.md","command":"x"}}`, "unknown", "a/b/c.md", 0},
		{"command首行提取", "", "", `{"tool_name":"Bash","tool_input":{"command":"line1` + `\n` + `line2"}}`, "Bash", "line1", 0},
		{"crlf首行", "", "", `{"tool_input":{"command":"go test` + `\r\n` + `second"}}`, "unknown", "go test", 0},
		{"camel容错键形", "", "", `{"toolName":"Edit","toolInput":{"command":"c"}}`, "Edit", "c", 0},
		{"两字段皆缺", "", "", `{"tool_name":"Bash"}`, "Bash", "", 0},
		{"300字截断200rune", "", "", `{"tool_input":{"command":"` + strings.Repeat("汉", 300) + `"}}`, "unknown", "", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			hookInjectStdin(t, tc.stdin)
			args := append([]string{"action"}, regIdentityArgs()...)
			args = append(args, "--events-dir", dir)
			if tc.tool != "" {
				args = append(args, "--tool", tc.tool)
			}
			if tc.summary != "" {
				args = append(args, "--summary", tc.summary)
			}
			runWantCode(t, "action 摘要回退链", 0, func() int {
				return RunHookGroup(args)
			})
			events := hookReadJSONL(t, filepath.Join(dir, "events.jsonl"))
			if len(events) != 1 {
				t.Fatalf("事件行数 = %d，期望 1", len(events))
			}
			if events[0]["tool"] != tc.wantTool {
				t.Errorf("tool = %v，期望 %q", events[0]["tool"], tc.wantTool)
			}
			gotSum, _ := events[0]["summary"].(string)
			if tc.wantSumLen > 0 {
				if utf8.RuneCountInString(gotSum) != tc.wantSumLen {
					t.Errorf("summary rune 数 = %d，期望 %d", utf8.RuneCountInString(gotSum), tc.wantSumLen)
				}
			} else if gotSum != tc.wantSum {
				t.Errorf("summary = %q，期望 %q", gotSum, tc.wantSum)
			}
		})
	}
}

// TestHookActionWriteFailureDegrades 事件写失败→降级：events.jsonl 被同目录名
// 占位（OpenFile 必败）→stderr 一行诊断、exit 0（观测层永不阻塞业务回合）。
func TestHookActionWriteFailureDegrades(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "events.jsonl"), 0o755); err != nil {
		t.Fatalf("建同名目录占位失败: %v", err)
	}
	hookInjectStdin(t, "")
	_, stderr := runWantCode(t, "action 写失败降级", 0, func() int {
		return RunHookGroup(append([]string{"action"},
			append(regIdentityArgs(), "--events-dir", dir)...))
	})
	if !strings.Contains(stderr, "事件") {
		t.Errorf("stderr 缺事件写失败诊断行: %q", stderr)
	}
}

// TestHookActionMissingIdentity 四参缺失→exit 2 用法错（§4.7，缺 --session）。
func TestHookActionMissingIdentity(t *testing.T) {
	hookInjectStdin(t, "")
	_, stderr := runWantCode(t, "action 缺身份四参", 2, func() int {
		return RunHookGroup([]string{"action",
			"--project", regAuthProject, "--column", regAuthColumn,
			"--role", regAuthRole})
	})
	if !strings.Contains(stderr, "--session") {
		t.Errorf("stderr 未指认缺失 flag --session: %q", stderr)
	}
}

// TestProgressSummaryPlaceholderStillRejected 防回归锚（P2-1 批内修复）：progress
// 命令 --summary 与 hook action --summary 同名——hook 侧的占位豁免必须是 fs 级
// 局部豁免，不得经全局名单泄漏关掉 progress 的占位防线（progress --summary 含
// 尖括号仍须「占位符」教学式拦截退 2）。断言锚=stderr 含「占位符」（区别于缺
// --batch 的同名退码，防假绿）。
func TestProgressSummaryPlaceholderStillRejected(t *testing.T) {
	_, stderr := runWantCode(t, "progress --summary 占位防线", 2, func() int {
		return RunProgressGroup([]string{"--summary", "含尖括号 a<b"})
	})
	if !strings.Contains(stderr, "占位符") {
		t.Errorf("progress --summary 含尖括号未被占位符防线拦截（fs 级豁免泄漏全局即红）: %q", stderr)
	}
}

// TestHookHeartbeatFilenameSanitized 心跳落名净化（P2-2 批内修复）：session 含
// 路径分隔符/冒号/穿越点时文件名收敛（各段保留 [A-Za-z0-9._-] 其余替换 _——
// 分隔符消亡=目录不逃逸），JSON 内容字段保留原文不丢信息；注入 dir 恰一份
// .json 产物、其父目录零逃逸产物。
func TestHookHeartbeatFilenameSanitized(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hb") // 不存在自动建（既有主链行为）
	rawSession := `a/b:c..d`
	hookInjectStdin(t, "")
	hookInjectProbe(t, true, nil)
	hookInjectSpawn(t, nil)
	runWantCode(t, "heartbeat 文件名净化", 0, func() int {
		return RunHookGroup(append([]string{"heartbeat"},
			append(hookIdentityArgs(),
				"--heartbeat-dir", dir,
				"--session", rawSession)...))
	})
	// 收敛落位：净化后期望名恰存在（`a/b:c..d` → `a_b_c..d`——'/'与':'替换 '_'，
	// 白名单内的 '.' 原样保留）。
	want := filepath.Join(dir, regAuthProject+"_"+regAuthColumn+"_a_b_c..d_"+regAuthRole+".json")
	m := hookUnmarshalFile(t, want)
	if m["session"] != rawSession {
		t.Errorf("JSON 内容 session = %v，期望原文 %q（净化只作用落名不丢信息）", m["session"], rawSession)
	}
	// 目录不逃逸：注入 dir 内文件全为 .json 且恰一份；父目录（t.TempDir() 根）
	// 零 .json 产物。
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读注入目录失败: %v", err)
	}
	jsonCount := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			jsonCount++
			continue
		}
		t.Errorf("注入目录出现非 json 产物 %q", e.Name())
	}
	if jsonCount != 1 {
		t.Errorf("注入目录 .json 份数 = %d，期望 1（收敛单文件）", jsonCount)
	}
	parentEntries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		t.Fatalf("读父目录失败: %v", err)
	}
	for _, e := range parentEntries {
		if strings.HasSuffix(e.Name(), ".json") {
			t.Errorf("父目录出现逃逸产物 %q（路径分隔符未被净化即红）", e.Name())
		}
	}
}

// TestHookHeartbeatClientBuildFailureSkipsSentinel 客户端构造失败降级分支覆盖
// （P3-3①）：--server 给非法形态（缺协议，ResolveServer fail-fast）→ 主职心跳
// 文件照常落位、stderr 一行「客户端构造失败」诊断、哨兵自检整体跳过（probe 与
// spawn 均不被触）、exit 0。
func TestHookHeartbeatClientBuildFailureSkipsSentinel(t *testing.T) {
	dir := t.TempDir()
	hookInjectStdin(t, "")
	hookInjectProbe(t, false, nil) // 若分支失效误走到 probe 即被此替身捕获计数
	calls := hookInjectSpawn(t, nil)
	_, stderr := runWantCode(t, "heartbeat 客户端构造失败降级", 0, func() int {
		return RunHookGroup(append([]string{"heartbeat"},
			append(hookIdentityArgs(),
				"--heartbeat-dir", dir,
				"--server", "127.0.0.1:8310")...)) // 重复 flag 后值胜出=非法形态
	})
	if len(*calls) != 0 {
		t.Errorf("客户端构造失败后 spawn 被调 %d 次，期望 0（自检整体跳过）", len(*calls))
	}
	if !strings.Contains(stderr, "客户端构造失败") {
		t.Errorf("stderr 缺客户端构造失败诊断行: %q", stderr)
	}
	hookUnmarshalFile(t, hookHeartbeatPath(dir)) // 主职心跳文件不受自检降级影响
}

// TestHookHeartbeatOversizeStdinDropped stdin 超限丢弃分支覆盖（P3-3②）：
// 8MB+17 字节输入（> hookStdinMaxBytes）→ 宽松契约整体丢弃（session_id 键缺席）
// →exit 0、心跳文件照常落位。
func TestHookHeartbeatOversizeStdinDropped(t *testing.T) {
	dir := t.TempDir()
	hookInjectStdin(t, `{"session_id":"`+strings.Repeat("x", 8<<20)+`"}`)
	hookInjectProbe(t, true, nil)
	hookInjectSpawn(t, nil)
	runWantCode(t, "heartbeat stdin 超限丢弃", 0, func() int {
		return RunHookGroup(append([]string{"heartbeat"},
			append(hookIdentityArgs(), "--heartbeat-dir", dir)...))
	})
	m := hookUnmarshalFile(t, hookHeartbeatPath(dir))
	if sess, ok := m["session_id"]; ok && sess != "" {
		t.Errorf("超限 stdin 的 session_id 不应透传: %v", sess)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 测试小工具（hook_test.go 内私有——命名防撞既有 helper）
// ─────────────────────────────────────────────────────────────────────────────

// boolJSON bool 转 JSON 字面量（canned 响应拼装用）。
func boolJSON(b bool) string {
	return strconv.FormatBool(b)
}

// ─────────────────────────────────────────────────────────────────────────────
// M-60 Phase B T1（task-m60-phaseb）：hook 通道绑定解析式——显式四参优先（现状
// 零破坏），显式缺→stdin session_id 凭据头-only hop1→serve 回显契约双头
// （X-Aiteam-Identity+Source——Phase A T2 唯一契约源）取绑定四元组；无绑定命中
// =stderr 诊断+降级 exit 0（观测层恒 0 惯例）；stdin 无 id=用法错退 2（现状）。
// 覆盖面=T0 实证主窗 only（子代理不触发 PostToolUse——账本 T0 段）。
// ─────────────────────────────────────────────────────────────────────────────

// hookEchoServe 回显契约假 serve（hop1 形态）：回显双头+2xx；mode=miss 时 404
// binding_not_found。
func hookEchoServe(t *testing.T, miss bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/projects" {
			t.Errorf("hop1 path = %q, want /api/v1/projects", r.URL.Path)
		}
		if r.Header.Get(types.HeaderAiteamHostSession) == "" {
			t.Error("hop1 缺窗凭据头（绑定解析形态）")
		}
		w.Header().Set(types.HeaderAiteamIdentity, "hb-p/c9/hb-win/executor")
		w.Header().Set(types.HeaderAiteamIdentitySource, "bound")
		if miss {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":{"code":"binding_not_found","message":"窗凭据尚无身份绑定"}}`))
			return
		}
		w.Write([]byte(`{"data":{"projects":[]}}`))
	}))
}

// TestHookHeartbeatBoundResolve heartbeat 绑定解析命中：显式缺+stdin id→hop1→
// 心跳文件落绑定四元组（非声明参）+补挂 spawn ident=绑定真身（显式参防 env 倒挂）。
func TestHookHeartbeatBoundResolve(t *testing.T) {
	ts := hookEchoServe(t, false)
	defer ts.Close()
	dir := filepath.Join(t.TempDir(), "hb")
	hookInjectStdin(t, `{"session_id":"sess_11111111-2222-4333-8444-555555555555"}`)
	hookInjectProbe(t, true, nil)
	calls := hookInjectSpawn(t, nil)

	stdout, _ := runWantCode(t, "heartbeat 绑定解析", 0, func() int {
		return RunHookGroup([]string{"heartbeat", "--server", ts.URL, "--heartbeat-dir", dir})
	})
	if stdout != "" {
		t.Errorf("stdout = %q，期望零输出", stdout)
	}
	m := hookUnmarshalFile(t, filepath.Join(dir, "hb-p_c9_hb-win_executor.json"))
	if m["project"] != "hb-p" || m["session"] != "hb-win" || m["role"] != "executor" {
		t.Errorf("心跳文件 = %v，期望绑定真身 hb-p/c9/hb-win/executor", m)
	}
	// 哨兵活（probe=true）=零补挂（不顶替纪律）——补挂面与绑定真身显式参锚
	// 归 TestHookHeartbeatBoundResolveSpawn 专测。
	if len(*calls) != 0 {
		t.Errorf("哨兵活时 spawn 被调 %d 次，期望 0（不顶替）", len(*calls))
	}
}

// TestHookHeartbeatBoundResolveSpawn heartbeat 绑定解析+哨兵死→补挂带绑定真身。
func TestHookHeartbeatBoundResolveSpawn(t *testing.T) {
	ts := hookEchoServe(t, false)
	defer ts.Close()
	dir := filepath.Join(t.TempDir(), "hb")
	hookInjectStdin(t, `{"session_id":"sess_11111111-2222-4333-8444-555555555555"}`)
	hookInjectProbe(t, false, nil) // 无活哨兵→补挂
	calls := hookInjectSpawn(t, nil)

	runWantCode(t, "heartbeat 绑定解析+补挂", 0, func() int {
		return RunHookGroup([]string{"heartbeat", "--server", ts.URL, "--heartbeat-dir", dir})
	})
	if len(*calls) != 1 {
		t.Fatalf("spawn = %d 次，期望 1", len(*calls))
	}
	got := (*calls)[0].ident
	if got.Project != "hb-p" || got.Session != "hb-win" || got.Role != "executor" {
		t.Errorf("补挂 ident = %v，期望绑定真身（显式参防 env 继承倒挂）", got)
	}
}

// TestHookHeartbeatBoundMissDegrades 绑定未命中降级：404 binding_not_found→
// stderr 诊断+退 0（观测层恒 0）+零心跳文件。
func TestHookHeartbeatBoundMissDegrades(t *testing.T) {
	ts := hookEchoServe(t, true)
	defer ts.Close()
	dir := filepath.Join(t.TempDir(), "hb")
	hookInjectStdin(t, `{"session_id":"sess_11111111-2222-4333-8444-555555555555"}`)
	hookInjectProbe(t, true, nil)
	hookInjectSpawn(t, nil)

	var code int
	_, stderr := runWantCode(t, "heartbeat 未命中降级", 0, func() int {
		code = RunHookGroup([]string{"heartbeat", "--server", ts.URL, "--heartbeat-dir", dir})
		return code
	})
	if code != 0 {
		t.Fatalf("未命中 = %d，期望降级 0", code)
	}
	if !strings.Contains(stderr, "binding") {
		t.Errorf("stderr 缺绑定诊断: %q", stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "hb-p_c9_hb-win_executor.json")); !os.IsNotExist(err) {
		t.Errorf("未命中竟落心跳文件，期望零落（err=%v）", err)
	}
}

// TestHookHeartbeatMissingAllUsageError 显式缺+零 stdin=用法错退 2（现状零破坏锚）。
func TestHookHeartbeatMissingAllUsageError(t *testing.T) {
	hookInjectStdin(t, "")
	hookInjectProbe(t, true, nil)
	hookInjectSpawn(t, nil)
	runWantCode(t, "heartbeat 双缺退 2", 2, func() int {
		return RunHookGroup([]string{"heartbeat", "--server", "http://127.0.0.1:1"})
	})
}

// TestHookActionBoundResolve action 绑定解析命中：显式缺+stdin id→事件行四字段=
// 绑定真身（meta 标注面）。
func TestHookActionBoundResolve(t *testing.T) {
	ts := hookEchoServe(t, false)
	defer ts.Close()
	eventsDir := filepath.Join(t.TempDir(), "ev")
	hookInjectStdin(t, `{"session_id":"sess_11111111-2222-4333-8444-555555555555","tool_name":"Bash","tool_input":{"command":"echo hi"}}`)

	runWantCode(t, "action 绑定解析", 0, func() int {
		return RunHookGroup([]string{"action", "--server", ts.URL, "--events-dir", eventsDir})
	})
	data, err := os.ReadFile(filepath.Join(eventsDir, "events.jsonl"))
	if err != nil {
		t.Fatalf("events.jsonl 缺失: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("事件行非 JSON: %v", err)
	}
	if m["project"] != "hb-p" || m["session"] != "hb-win" || m["role"] != "executor" {
		t.Errorf("事件行 = %v，期望绑定真身四字段", m)
	}
}
