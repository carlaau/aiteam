package keeper

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// ─────────────────────────────────────────────────────────────────────────────
// 测试基座：临时文件/目录与合法基线配置构造器
// ─────────────────────────────────────────────────────────────────────────────

// tempFile 在独立临时目录落一个内容文件并返回路径（db_path/provider_config_path
// 等存在性预检的「存在」侧样本）。
func tempFile(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatalf("写临时文件失败: %v", err)
	}
	return p
}

// validConfig 构造一份全字段合法的基线配置：各非法形态用例在此基础上单点变异，
// 保证每个拒绝用例只暴露一种诊断源。
func validConfig(t *testing.T) *KeeperConfig {
	t.Helper()
	dir := t.TempDir()
	// P2-6 后 ValidateConfig 预检模板首 token 可定位性（LookPath）——基线模板首
	// token 改用测试进程自身可执行路径（同 roundstub 先例，LookPath 必命中），假名
	// "cli" 形态会误红合法基线；路径含空白会被模板拆分散列（Fields 先于替换），
	// 该环境形态直接跳过（保语义，非本测试标的）。
	bin, err := os.Executable()
	if err != nil || strings.ContainsAny(bin, " \t\n\r") {
		t.Skipf("测试进程可执行路径不可用或含空白（模板按空白拆分不可用）: %q err=%v", bin, err)
	}
	return &KeeperConfig{
		Targets: []KeeperTarget{{
			Project: "proj-a", Column: "col-a", Session: "sess-1", Role: "executor_A",
			Cwd: dir, BaselineSeq: 7,
		}},
		DBPath:             tempFile(t, "aiteam.db"),
		Server:             "http://127.0.0.1:19001",
		Token:              "tok",
		CommandTemplate:    bin + " -p {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}}",
		IntervalSeconds:    15,
		RunTimeoutSeconds:  600,
		MaxConcurrent:      3,
		MaxRunsPerHour:     20,
		EnvAllowlist:       []string{"PATH", "TEMP"},
		ProviderConfigPath: tempFile(t, "provider.json"),
	}
}

// writeConfigFile 把 JSON 内容落为临时 keeper.json，返回路径供 LoadKeeperConfig。
func writeConfigFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "keeper.json")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("写临时配置失败: %v", err)
	}
	return p
}

// fullValidJSON 全字段合法配置 JSON（含可选段 baseline_seq/env_allowlist/
// provider_config_path 与全量四个占位符），供加载测试逐字段比对。
func fullValidJSON(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	db := filepath.Join(dir, "aiteam.db")
	if err := os.WriteFile(db, []byte{}, 0o644); err != nil {
		t.Fatalf("写临时库文件失败: %v", err)
	}
	return fmt.Sprintf(`{
  "targets": [
    {"project": "proj-a", "column": "col-a", "session": "sess-1", "role": "executor_A", "cwd": %q, "baseline_seq": 7}
  ],
  "db_path": %q,
  "server": "http://127.0.0.1:19001",
  "token": "tok",
  "command_template": "cli -p {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}} --resume {{CLI_SESSION_ID}}",
  "interval_seconds": 15,
  "run_timeout_seconds": 600,
  "max_concurrent": 3,
  "max_runs_per_hour": 20,
  "env_allowlist": ["PATH", "TEMP"],
  "provider_config_path": %q
}`, dir, db, filepath.Join(dir, "provider.json"))
}

// minimalValidJSON 只含必填字段的配置 JSON（可省字段全部缺席→缺省补全面）。
func minimalValidJSON(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	db := filepath.Join(dir, "aiteam.db")
	if err := os.WriteFile(db, []byte{}, 0o644); err != nil {
		t.Fatalf("写临时库文件失败: %v", err)
	}
	return fmt.Sprintf(`{
  "targets": [{"project": "p", "column": "c", "session": "s", "role": "controller", "cwd": %q}],
  "db_path": %q,
  "server": "http://127.0.0.1:19001",
  "token": "tok",
  "command_template": "cli -p {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}}"
}`, dir, db)
}

// ─────────────────────────────────────────────────────────────────────────────
// User-Agent 横切面（AC4③ 断言基座）
// ─────────────────────────────────────────────────────────────────────────────

func TestUserAgentFormat(t *testing.T) {
	if got := UserAgent(); got != "aiteam-keeper/dev" {
		t.Errorf("UserAgent() 缺省值 = %q，期望 %q", got, "aiteam-keeper/dev")
	}
	old := KeeperUserAgentVersion
	KeeperUserAgentVersion = "v0.5.0-test"
	t.Cleanup(func() { KeeperUserAgentVersion = old })
	if got := UserAgent(); got != "aiteam-keeper/v0.5.0-test" {
		t.Errorf("UserAgent() 注入版本后 = %q，期望 %q", got, "aiteam-keeper/v0.5.0-test")
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// LoadKeeperConfig：加载与缺省补全
// ─────────────────────────────────────────────────────────────────────────────

func TestLoadKeeperConfig_FullFields(t *testing.T) {
	path := writeConfigFile(t, fullValidJSON(t))
	cfg, err := LoadKeeperConfig(path)
	if err != nil {
		t.Fatalf("LoadKeeperConfig(%s) 意外失败: %v", path, err)
	}
	if len(cfg.Targets) != 1 {
		t.Fatalf("targets 数 = %d，期望 1", len(cfg.Targets))
	}
	wantTarget := KeeperTarget{
		Project: "proj-a", Column: "col-a", Session: "sess-1", Role: "executor_A",
		Cwd: cfg.Targets[0].Cwd, BaselineSeq: 7,
	}
	if !reflect.DeepEqual(cfg.Targets[0], wantTarget) {
		t.Errorf("targets[0] = %+v，期望 %+v", cfg.Targets[0], wantTarget)
	}
	if cfg.DBPath == "" || cfg.Server != "http://127.0.0.1:19001" || cfg.Token != "tok" {
		t.Errorf("必填字段回读不符: db_path=%q server=%q token=%q", cfg.DBPath, cfg.Server, cfg.Token)
	}
	wantTpl := "cli -p {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}} --resume {{CLI_SESSION_ID}}"
	if cfg.CommandTemplate != wantTpl {
		t.Errorf("command_template = %q，期望 %q", cfg.CommandTemplate, wantTpl)
	}
	if cfg.IntervalSeconds != 15 || cfg.RunTimeoutSeconds != 600 ||
		cfg.MaxConcurrent != 3 || cfg.MaxRunsPerHour != 20 {
		t.Errorf("显式数值字段回读不符: interval=%d run_timeout=%d max_concurrent=%d max_runs=%d",
			cfg.IntervalSeconds, cfg.RunTimeoutSeconds, cfg.MaxConcurrent, cfg.MaxRunsPerHour)
	}
	if !reflect.DeepEqual(cfg.EnvAllowlist, []string{"PATH", "TEMP"}) {
		t.Errorf("env_allowlist = %v，期望 [PATH TEMP]", cfg.EnvAllowlist)
	}
	if cfg.ProviderConfigPath == "" {
		t.Errorf("provider_config_path 回读为空，期望非空")
	}
}

func TestLoadKeeperConfig_Defaults(t *testing.T) {
	path := writeConfigFile(t, minimalValidJSON(t))
	cfg, err := LoadKeeperConfig(path)
	if err != nil {
		t.Fatalf("LoadKeeperConfig(%s) 意外失败: %v", path, err)
	}
	if cfg.IntervalSeconds != DefaultIntervalSeconds {
		t.Errorf("interval_seconds 缺省 = %d，期望 %d", cfg.IntervalSeconds, DefaultIntervalSeconds)
	}
	if cfg.RunTimeoutSeconds != DefaultRunTimeoutSeconds {
		t.Errorf("run_timeout_seconds 缺省 = %d，期望 %d", cfg.RunTimeoutSeconds, DefaultRunTimeoutSeconds)
	}
	if cfg.MaxConcurrent != DefaultMaxConcurrent {
		t.Errorf("max_concurrent 缺省 = %d，期望 %d", cfg.MaxConcurrent, DefaultMaxConcurrent)
	}
	if cfg.MaxRunsPerHour != DefaultMaxRunsPerHour {
		t.Errorf("max_runs_per_hour 缺省 = %d，期望 %d", cfg.MaxRunsPerHour, DefaultMaxRunsPerHour)
	}
	if !reflect.DeepEqual(cfg.EnvAllowlist, DefaultEnvAllowlist()) {
		t.Errorf("env_allowlist 缺省 = %v，期望 DefaultEnvAllowlist() = %v", cfg.EnvAllowlist, DefaultEnvAllowlist())
	}
	if cfg.ProviderConfigPath != "" {
		t.Errorf("provider_config_path 缺省 = %q，期望空串", cfg.ProviderConfigPath)
	}
	if cfg.Targets[0].BaselineSeq != 0 {
		t.Errorf("baseline_seq 缺省 = %d，期望 0（自动取值）", cfg.Targets[0].BaselineSeq)
	}
}

func TestDefaultEnvAllowlist_ContentAndCopy(t *testing.T) {
	want := []string{
		"path", "systemroot", "windir", "comspec", "pathext", "temp", "tmp", "tmpdir",
		"HOME", "USERPROFILE",
		"ZCODE_DATA_BASE_DIR",
		"ZCODE_PERSONAL_PROVIDER_CONFIG_FILE",
		"AITEAM_SERVER", "AITEAM_TOKEN", "AITEAM_BIN",
	}
	got := DefaultEnvAllowlist()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("DefaultEnvAllowlist() = %v，期望 %v", got, want)
	}
	// 防御性拷贝语义：调用方改返回切片不得污染包级缺省清单。
	got[0] = "HACKED"
	again := DefaultEnvAllowlist()
	if again[0] == "HACKED" {
		t.Errorf("DefaultEnvAllowlist() 返回了共享底层数组：调用方写入污染了包级缺省清单")
	}
}

func TestLoadKeeperConfig_FileNotExist(t *testing.T) {
	_, err := LoadKeeperConfig(filepath.Join(t.TempDir(), "no-such-keeper.json"))
	if err == nil {
		t.Fatalf("配置文件不存在时未报错（拒起失败）")
	}
	if !strings.Contains(err.Error(), "配置文件不存在") {
		t.Errorf("诊断不含「配置文件不存在」: %v", err)
	}
}

func TestLoadKeeperConfig_BadJSON(t *testing.T) {
	path := writeConfigFile(t, `{"targets": [broken`)
	_, err := LoadKeeperConfig(path)
	if err == nil {
		t.Fatalf("JSON 语法坏时未报错")
	}
	if !strings.Contains(err.Error(), "解析配置文件") {
		t.Errorf("诊断不含「解析配置文件」: %v", err)
	}
}

func TestLoadKeeperConfig_UnknownFieldRejected(t *testing.T) {
	// 字段名打错（db_paht）必须拒起而非静默缺省——静默回落正是本配置面要杜绝的失败形态。
	body := strings.Replace(minimalValidJSON(t), `"db_path"`, `"db_paht"`, 1)
	path := writeConfigFile(t, body)
	_, err := LoadKeeperConfig(path)
	if err == nil {
		t.Fatalf("未知字段未拒起（静默忽略会变成缺省值假象）")
	}
	if !strings.Contains(err.Error(), "unknown field") {
		t.Errorf("诊断不含 unknown field 指认: %v", err)
	}
}

func TestLoadKeeperConfig_EnvAllowlistDedup(t *testing.T) {
	base := minimalValidJSON(t)
	body := strings.Replace(base,
		`"command_template"`,
		`"env_allowlist": ["PATH", "path", "TEMP", "PATH", "tmp", "TMPDIR"], "command_template"`, 1)
	path := writeConfigFile(t, body)
	cfg, err := LoadKeeperConfig(path)
	if err != nil {
		t.Fatalf("LoadKeeperConfig 意外失败: %v", err)
	}
	want := []string{"PATH", "TEMP", "tmp", "TMPDIR"}
	if !reflect.DeepEqual(cfg.EnvAllowlist, want) {
		t.Errorf("env_allowlist 去重结果 = %v，期望 %v（大小写不敏感去重、保留首次出现形态与顺序）",
			cfg.EnvAllowlist, want)
	}
}

func TestLoadKeeperConfig_ExplicitEmptyAllowlist(t *testing.T) {
	// 显式 [] 与缺席（nil）语义分立：显式空=使用者明示「不注入任何环境变量」，保留不回填缺省。
	body := strings.Replace(minimalValidJSON(t),
		`"command_template"`, `"env_allowlist": [], "command_template"`, 1)
	path := writeConfigFile(t, body)
	cfg, err := LoadKeeperConfig(path)
	if err != nil {
		t.Fatalf("LoadKeeperConfig 意外失败: %v", err)
	}
	if cfg.EnvAllowlist == nil || len(cfg.EnvAllowlist) != 0 {
		t.Errorf("显式空 env_allowlist = %#v，期望非 nil 空切片（不回填缺省）", cfg.EnvAllowlist)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// ValidateConfig：本地六项 + db 预检 + server/token 必填 + 数值面（聚合诊断）
// ─────────────────────────────────────────────────────────────────────────────

func TestValidateConfig_Nil(t *testing.T) {
	err := ValidateConfig(nil)
	if err == nil || !strings.Contains(err.Error(), "配置为空") {
		t.Errorf("ValidateConfig(nil) = %v，期望诊断含「配置为空」", err)
	}
}

func TestValidateConfig(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(c *KeeperConfig)
		wantErr []string // 期望诊断全部出现的子串；nil=期望合法
	}{
		{"合法全字段", nil, nil},
		{"坐标清单为空", func(c *KeeperConfig) { c.Targets = nil },
			[]string{"targets", "坐标清单为空"}},
		{"cwd 目录不存在", func(c *KeeperConfig) { c.Targets[0].Cwd = filepath.Join(c.Targets[0].Cwd, "no-such-dir") },
			[]string{"targets[0].cwd", "目录不存在"}},
		{"cwd 是文件不是目录", func(c *KeeperConfig) { c.Targets[0].Cwd = tempFile(t, "plain.txt") },
			[]string{"targets[0].cwd", "不是目录"}},
		{"cwd 为空", func(c *KeeperConfig) { c.Targets[0].Cwd = "" },
			[]string{"targets[0].cwd"}},
		{"未知占位符", func(c *KeeperConfig) {
			c.CommandTemplate = "cli {{FOO}} -p {{MESSAGE}} --cwd {{CWD}} --file {{PROMPT_FILE}}"
		}, []string{"command_template", "未知占位符 {{FOO}}"}},
		{"缺 MESSAGE", func(c *KeeperConfig) {
			c.CommandTemplate = "cli --cwd {{CWD}} --file {{PROMPT_FILE}}"
		}, []string{"command_template", "缺少必需占位符", "{{MESSAGE}}"}},
		{"缺 CWD", func(c *KeeperConfig) {
			c.CommandTemplate = "cli -p {{MESSAGE}} --file {{PROMPT_FILE}}"
		}, []string{"command_template", "缺少必需占位符", "{{CWD}}"}},
		{"缺 PROMPT_FILE", func(c *KeeperConfig) {
			c.CommandTemplate = "cli -p {{MESSAGE}} --cwd {{CWD}}"
		}, []string{"command_template", "缺少必需占位符", "{{PROMPT_FILE}}"}},
		{"模板零占位符", func(c *KeeperConfig) { c.CommandTemplate = "cli -p hello" },
			[]string{"{{MESSAGE}}", "{{CWD}}", "{{PROMPT_FILE}}"}},
		{"未闭合花括号", func(c *KeeperConfig) {
			c.CommandTemplate = "cli -p {{MESSAGE}} --cwd {{CWD}} --file {{PROMPT_FILE}} tail {{"
		}, []string{"command_template", "未闭合"}},
		{"首 token 不可定位", func(c *KeeperConfig) {
			// P2-6：PATH+PATHEXT 全不命中的确定性缺失形态（同 spawn_test 先例）——
			// R1「启动即校验、失败即拒起」须覆盖执行端，否则每次命中才 failed 终态。
			c.CommandTemplate = "no-such-keeper-executable-xyz -p {{MESSAGE}} --cwd {{CWD}} --file {{PROMPT_FILE}}"
		}, []string{"command_template", "不可定位"}},
		{"白名单非法条目", func(c *KeeperConfig) {
			c.EnvAllowlist = []string{"PATH", "1BAD", "HAS SPACE", "A-B"}
		}, []string{"env_allowlist[1]", "env_allowlist[2]", "env_allowlist[3]"}},
		{"role 非法 boss", func(c *KeeperConfig) { c.Targets[0].Role = "boss" },
			[]string{"targets[0].role", "role 形态非法"}},
		{"坐标重复", func(c *KeeperConfig) { c.Targets = append(c.Targets, c.Targets[0]) },
			[]string{"targets[1]", "坐标重复"}},
		{"db_path 库文件不存在", func(c *KeeperConfig) { c.DBPath = filepath.Join(t.TempDir(), "nope.db") },
			[]string{"db_path", "库文件不存在"}},
		{"db_path 缺失", func(c *KeeperConfig) { c.DBPath = "" },
			[]string{"db_path", "必填字段缺失"}},
		{"db_path 是目录", func(c *KeeperConfig) { c.DBPath = t.TempDir() },
			[]string{"db_path", "不是库文件"}},
		{"server 缺失", func(c *KeeperConfig) { c.Server = "" },
			[]string{"server", "必填字段缺失"}},
		{"server 非法地址", func(c *KeeperConfig) { c.Server = "127.0.0.1:8310" },
			[]string{"server", "服务地址无效"}},
		{"token 缺失", func(c *KeeperConfig) { c.Token = "" },
			[]string{"token", "必填字段缺失"}},
		{"数值非法", func(c *KeeperConfig) { c.IntervalSeconds = -1; c.MaxRunsPerHour = 0 },
			[]string{"interval_seconds", "max_runs_per_hour"}},
		{"baseline_seq 为负", func(c *KeeperConfig) { c.Targets[0].BaselineSeq = -3 },
			[]string{"targets[0].baseline_seq"}},
		{"聚合诊断多项并列", func(c *KeeperConfig) {
			c.Token = ""
			c.DBPath = filepath.Join(t.TempDir(), "nope.db")
			c.Targets[0].Role = "boss"
		}, []string{"token: 必填字段缺失", "库文件不存在", "role 形态非法"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig(t)
			if tc.mutate != nil {
				tc.mutate(cfg)
			}
			err := ValidateConfig(cfg)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("期望合法，实际拒起: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("期望拒起（诊断须含 %v），实际通过", tc.wantErr)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("诊断不含 %q: %v", want, err)
				}
			}
		})
	}
}

func TestValidateConfig_RoleForms(t *testing.T) {
	validRoles := []string{"controller", "executor", "executor_A", "executor_web-1", "executor_9"}
	for _, role := range validRoles {
		t.Run("合法_"+role, func(t *testing.T) {
			cfg := validConfig(t)
			cfg.Targets[0].Role = role
			if err := ValidateConfig(cfg); err != nil {
				t.Errorf("role %q 期望合法，实际拒起: %v", role, err)
			}
		})
	}
	invalidRoles := []string{"boss", "executor_", "EXECUTOR_A", "executor A", "controller_x", "Executor", ""}
	for _, role := range invalidRoles {
		t.Run("非法_"+role, func(t *testing.T) {
			cfg := validConfig(t)
			cfg.Targets[0].Role = role
			err := ValidateConfig(cfg)
			if err == nil {
				t.Fatalf("role %q 期望拒起，实际通过", role)
			}
			if !strings.Contains(err.Error(), "role 形态非法") {
				t.Errorf("诊断不含「role 形态非法」: %v", err)
			}
		})
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// ValidateAgainstServer：服务端两项（httptest 桩）+ UA 断言
// ─────────────────────────────────────────────────────────────────────────────

// stubRec 桩服务端请求记录：逐路径命中数与 User-Agent 清单（探活/栏目查询去重
// 断言与 AC4③ UA 断言共用）。
type stubRec struct {
	mu   sync.Mutex
	uas  map[string][]string
	hits map[string]int
	ids  map[string][]map[string]string // 逐路径身份四头快照（X-Aiteam-*，T6 补断言面）
}

func newStubRec() *stubRec {
	return &stubRec{uas: map[string][]string{}, hits: map[string]int{},
		ids: map[string][]map[string]string{}}
}

func (s *stubRec) record(r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hits[r.URL.Path]++
	s.uas[r.URL.Path] = append(s.uas[r.URL.Path], r.UserAgent())
	s.ids[r.URL.Path] = append(s.ids[r.URL.Path], map[string]string{
		"X-Aiteam-Project": r.Header.Get("X-Aiteam-Project"),
		"X-Aiteam-Column":  r.Header.Get("X-Aiteam-Column"),
		"X-Aiteam-Session": r.Header.Get("X-Aiteam-Session"),
		"X-Aiteam-Role":    r.Header.Get("X-Aiteam-Role"),
	})
}

// identHeaders 逐路径身份四头快照（快照副本）。
func (s *stubRec) identHeaders(path string) []map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]string, 0, len(s.ids[path]))
	for _, m := range s.ids[path] {
		c := make(map[string]string, len(m))
		for k, v := range m {
			c[k] = v
		}
		out = append(out, c)
	}
	return out
}

func (s *stubRec) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

func (s *stubRec) allUAs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, list := range s.uas {
		out = append(out, list...)
	}
	return out
}

// projectFromColumnsPath 从 /api/v1/projects/{code}/columns 反解项目 code（PathEscape 对称）。
func projectFromColumnsPath(p string) (string, bool) {
	const prefix, suffix = "/api/v1/projects/", "/columns"
	if !strings.HasPrefix(p, prefix) || !strings.HasSuffix(p, suffix) {
		return "", false
	}
	name, err := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(p, prefix), suffix))
	if err != nil || name == "" {
		return "", false
	}
	return name, true
}

// newValidStub 起一个对齐真实 serve 响应形状的桩服务端：GET /api/v1/ping →
// {"data":{...}}；GET /api/v1/projects/{code}/columns → {"data":{"columns":[...]}}
// （项目不在 columns 清单 → 404 {"error":{"code":"project_not_found",...}}）。
// override 非 nil 时先行调用，返回 true 表示已自答响应（失败形态注入点）。
func newValidStub(t *testing.T, columns map[string][]string, override func(w http.ResponseWriter, r *http.Request) bool) (*httptest.Server, *stubRec) {
	t.Helper()
	rec := newStubRec()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if override != nil && override(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/ping":
			fmt.Fprint(w, `{"data":{"version":"dev","now":"2026-12-11T00:00:00Z"}}`)
		default:
			proj, ok := projectFromColumnsPath(r.URL.Path)
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":{"code":"not_found","message":"路径不存在"}}`)
				return
			}
			cols, ok := columns[proj]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprintf(w, `{"error":{"code":"project_not_found","message":"项目不存在: %s"}}`, proj)
				return
			}
			var sb strings.Builder
			sb.WriteString(`{"data":{"columns":[`)
			for i, c := range cols {
				if i > 0 {
					sb.WriteString(",")
				}
				fmt.Fprintf(&sb, `{"code":%q}`, c)
			}
			sb.WriteString(`]}}`)
			fmt.Fprint(w, sb.String())
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, rec
}

// serverTestConfig 以合法基线为底换桩地址与目标清单。
func serverTestConfig(t *testing.T, srvURL string, targets []KeeperTarget) *KeeperConfig {
	t.Helper()
	c := validConfig(t)
	c.Server = srvURL
	c.Targets = targets
	return c
}

func TestValidateAgainstServer_Nil(t *testing.T) {
	err := ValidateAgainstServer(nil, nil)
	if err == nil || !strings.Contains(err.Error(), "配置为空") {
		t.Errorf("ValidateAgainstServer(nil) = %v，期望诊断含「配置为空」", err)
	}
}

func TestValidateAgainstServer_Ok(t *testing.T) {
	srv, rec := newValidStub(t, map[string][]string{
		"proj-a": {"col-a", "col-b"},
		"proj-b": {"col-x"},
	}, nil)
	dir := t.TempDir()
	cfg := serverTestConfig(t, srv.URL, []KeeperTarget{
		{Project: "proj-a", Column: "col-a", Session: "s1", Role: "executor_A", Cwd: dir},
		{Project: "proj-a", Column: "col-b", Session: "s2", Role: "executor_B", Cwd: dir},
		{Project: "proj-b", Column: "col-x", Session: "s3", Role: "controller", Cwd: dir},
	})
	if err := ValidateAgainstServer(cfg, srv.Client()); err != nil {
		t.Fatalf("期望校验通过，实际拒起: %v", err)
	}
	// 探活恰 1 次；栏目查询=逐坐标一次（b1-T6 实机回写：查询必带该坐标自己的
	// 身份四头——同项目多坐标不再合并，头值随坐标走，见 IdentityHeaders 断言）。
	if got := rec.count("/api/v1/ping"); got != 1 {
		t.Errorf("ping 请求数 = %d，期望 1", got)
	}
	if got := rec.count("/api/v1/projects/proj-a/columns"); got != 2 {
		t.Errorf("proj-a 栏目查询数 = %d，期望 2（逐坐标一次）", got)
	}
	if got := rec.count("/api/v1/projects/proj-b/columns"); got != 1 {
		t.Errorf("proj-b 栏目查询数 = %d，期望 1", got)
	}
}

// TestValidateAgainstServer_IdentityHeaders 栏目查询身份四头断言（b1-T6 实机
// 回写锚）：真实 serve 心跳中间件对 /api/v1/projects/{code}/columns 强制
// X-Aiteam-Project/Column/Session/Role 四头（缺任一=400 missing_header，keeper
// 拒起）——桩断言逐坐标查询带该坐标自己的四头且值=坐标值，防回归锚。
func TestValidateAgainstServer_IdentityHeaders(t *testing.T) {
	srv, rec := newValidStub(t, map[string][]string{
		"proj-a": {"col-a", "col-b"},
	}, nil)
	dir := t.TempDir()
	cfg := serverTestConfig(t, srv.URL, []KeeperTarget{
		{Project: "proj-a", Column: "col-a", Session: "s1", Role: "executor_A", Cwd: dir},
		{Project: "proj-a", Column: "col-b", Session: "s2", Role: "executor_B", Cwd: dir},
	})
	if err := ValidateAgainstServer(cfg, srv.Client()); err != nil {
		t.Fatalf("期望校验通过，实际拒起: %v", err)
	}
	const path = "/api/v1/projects/proj-a/columns"
	got := rec.identHeaders(path)
	want := []map[string]string{
		{"X-Aiteam-Project": "proj-a", "X-Aiteam-Column": "col-a", "X-Aiteam-Session": "s1", "X-Aiteam-Role": "executor_A"},
		{"X-Aiteam-Project": "proj-a", "X-Aiteam-Column": "col-b", "X-Aiteam-Session": "s2", "X-Aiteam-Role": "executor_B"},
	}
	if len(got) != len(want) {
		t.Fatalf("栏目查询请求数 = %d，期望 %d（逐坐标一次，各带自己的身份四头）", len(got), len(want))
	}
	for i, w := range want {
		for k, v := range w {
			if got[i][k] != v {
				t.Errorf("栏目查询第 %d 次 %s = %q，期望 %q（身份四头缺失或值漂移=真实 serve 400 missing_header 拒起形态）",
					i+1, k, got[i][k], v)
			}
		}
	}
	// 探活端点不强制四头（middleware 豁免表，b1-spec §二 ping/version 豁免）——
	// 带不带均可通过；此处只断言探活仍恰 1 次不受改动影响。
	if n := rec.count("/api/v1/ping"); n != 1 {
		t.Errorf("ping 请求数 = %d，期望 1", n)
	}
}

func TestValidateAgainstServer_Failures(t *testing.T) {
	cases := []struct {
		name    string
		columns map[string][]string
		targets []KeeperTarget
		wantErr []string
	}{
		{"项目不存在", map[string][]string{"proj-a": {"col-a"}},
			[]KeeperTarget{{Project: "proj-z", Column: "col-a", Session: "s", Role: "executor_A", Cwd: "unused"}},
			[]string{"项目不存在", "proj-z"}},
		{"栏目不存在", map[string][]string{"proj-a": {"col-a"}},
			[]KeeperTarget{{Project: "proj-a", Column: "col-z", Session: "s", Role: "executor_A", Cwd: "unused"}},
			[]string{"栏目不存在", "col-z", "targets[0].column"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newValidStub(t, tc.columns, nil)
			cfg := serverTestConfig(t, srv.URL, tc.targets)
			err := ValidateAgainstServer(cfg, srv.Client())
			if err == nil {
				t.Fatalf("期望拒起（诊断须含 %v），实际通过", tc.wantErr)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("诊断不含 %q: %v", want, err)
				}
			}
		})
	}
}

func TestValidateAgainstServer_ProbeHTTP500(t *testing.T) {
	srv, _ := newValidStub(t, map[string][]string{"proj-a": {"col-a"}},
		func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/api/v1/ping" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"error":{"code":"internal_error","message":"boom"}}`)
				return true
			}
			return false
		})
	cfg := serverTestConfig(t, srv.URL, []KeeperTarget{
		{Project: "proj-a", Column: "col-a", Session: "s", Role: "executor_A", Cwd: "unused"},
	})
	err := ValidateAgainstServer(cfg, srv.Client())
	if err == nil {
		t.Fatalf("探活 500 期望拒起，实际通过")
	}
	for _, want := range []string{"探活失败", "500"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("诊断不含 %q: %v", want, err)
		}
	}
}

func TestValidateAgainstServer_ProbeUnreachable(t *testing.T) {
	srv, _ := newValidStub(t, map[string][]string{"proj-a": {"col-a"}}, nil)
	addr := srv.URL
	srv.Close() // 先关再探：连接拒绝=网络不可达形态
	cfg := serverTestConfig(t, addr, []KeeperTarget{
		{Project: "proj-a", Column: "col-a", Session: "s", Role: "executor_A", Cwd: "unused"},
	})
	err := ValidateAgainstServer(cfg, srv.Client())
	if err == nil {
		t.Fatalf("服务不可达期望拒起，实际通过")
	}
	if !strings.Contains(err.Error(), "探活失败") {
		t.Errorf("诊断不含「探活失败」: %v", err)
	}
}

func TestValidateAgainstServer_UserAgent(t *testing.T) {
	srv, rec := newValidStub(t, map[string][]string{"proj-a": {"col-a"}}, nil)
	old := KeeperUserAgentVersion
	KeeperUserAgentVersion = "9.9.9-test"
	t.Cleanup(func() { KeeperUserAgentVersion = old })
	cfg := serverTestConfig(t, srv.URL, []KeeperTarget{
		{Project: "proj-a", Column: "col-a", Session: "s", Role: "executor_A", Cwd: "unused"},
	})
	if err := ValidateAgainstServer(cfg, srv.Client()); err != nil {
		t.Fatalf("期望校验通过，实际拒起: %v", err)
	}
	// AC4③ 断言基座：keeper 发出的每个请求 UA=aiteam-keeper/<注入版本>。
	if got := rec.count("/api/v1/ping"); got != 1 {
		t.Errorf("ping 请求数 = %d，期望 1", got)
	}
	if got := rec.count("/api/v1/projects/proj-a/columns"); got != 1 {
		t.Errorf("栏目查询数 = %d，期望 1", got)
	}
	uas := rec.allUAs()
	if len(uas) < 2 {
		t.Fatalf("捕获 UA 数 = %d，期望 ≥2（探活+栏目查询）", len(uas))
	}
	for _, ua := range uas {
		if ua != "aiteam-keeper/9.9.9-test" {
			t.Errorf("请求 UA = %q，期望 %q", ua, "aiteam-keeper/9.9.9-test")
		}
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// v0.5-b4 T6：坐标级 CommandTemplateOverride（role 分流模板）——解析校验面。
// ─────────────────────────────────────────────────────────────────────────────

// TestValidateConfigTargetOverride T6 解析校验面：override 非空时占位符契约与
// 首 token 可定位性同主模板口径逐坐标校验（诊断字段 targets[i].
// command_template_override）；缺席=零校验负担（回落主模板）；Load 面透传。
func TestValidateConfigTargetOverride(t *testing.T) {
	bin, err := os.Executable()
	if err != nil || strings.ContainsAny(bin, " \t\n\r") {
		t.Skipf("测试进程可执行路径不可用或含空白: %q err=%v", bin, err)
	}
	goodOverride := bin + " relay -p {{MESSAGE}} --cwd {{CWD}} --file {{PROMPT_FILE}}"

	cases := []struct {
		name    string
		mutate  func(c *KeeperConfig)
		wantErr []string
	}{
		{"override 合法通过", func(c *KeeperConfig) {
			c.Targets[0].CommandTemplateOverride = goodOverride
		}, nil},
		{"override 缺必需占位符", func(c *KeeperConfig) {
			c.Targets[0].CommandTemplateOverride = bin + " relay --cwd {{CWD}} --file {{PROMPT_FILE}}"
		}, []string{"targets[0].command_template_override", "缺少必需占位符", "{{MESSAGE}}"}},
		{"override 未知占位符", func(c *KeeperConfig) {
			c.Targets[0].CommandTemplateOverride = bin + " relay {{FOO}} -p {{MESSAGE}} --cwd {{CWD}} --file {{PROMPT_FILE}}"
		}, []string{"targets[0].command_template_override", "未知占位符 {{FOO}}"}},
		{"override 未闭合花括号", func(c *KeeperConfig) {
			c.Targets[0].CommandTemplateOverride = bin + " relay -p {{MESSAGE}} --cwd {{CWD}} --file {{PROMPT_FILE}} tail {{"
		}, []string{"targets[0].command_template_override", "未闭合"}},
		{"override 首 token 不可定位", func(c *KeeperConfig) {
			c.Targets[0].CommandTemplateOverride = "no-such-keeper-relay-xyz -p {{MESSAGE}} --cwd {{CWD}} --file {{PROMPT_FILE}}"
		}, []string{"targets[0].command_template_override", "不可定位"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := validConfig(t)
			tc.mutate(c)
			err := ValidateConfig(c)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("应合法，got: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("应校验失败（override 笔误静默放行=命中期才 failed）")
			}
			for _, sub := range tc.wantErr {
				if !strings.Contains(err.Error(), sub) {
					t.Fatalf("诊断缺 %q，got: %v", sub, err)
				}
			}
		})
	}

	// Load 面：keeper.json 的 command_template_override 透传进 KeeperTarget。
	dir := t.TempDir()
	p := writeConfigFile(t, fmt.Sprintf(`{
  "targets": [
    {"project": "p", "column": "c", "session": "s", "role": "controller", "cwd": %q,
     "command_template_override": "relay-bin -p {{MESSAGE}} --cwd {{CWD}} --file {{PROMPT_FILE}}"}
  ],
  "db_path": %q, "server": "http://127.0.0.1:19001", "token": "t",
  "command_template": "main-bin -p {{MESSAGE}} --cwd {{CWD}} --file {{PROMPT_FILE}}"
}`, dir, tempFile(t, "db.sqlite")))
	cfg, err := LoadKeeperConfig(p)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if got := cfg.Targets[0].CommandTemplateOverride; got != "relay-bin -p {{MESSAGE}} --cwd {{CWD}} --file {{PROMPT_FILE}}" {
		t.Fatalf("command_template_override 未透传，got %q", got)
	}
	if cfg.CommandTemplate != "main-bin -p {{MESSAGE}} --cwd {{CWD}} --file {{PROMPT_FILE}}" {
		t.Fatalf("主模板被误改: %q", cfg.CommandTemplate)
	}
}
