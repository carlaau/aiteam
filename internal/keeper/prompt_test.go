package keeper

// prompt_test.go —— 轻模板六段组文与消息组文/模板实例化单测（b1-spec R7.3/R4.4，
// M-44）：六段骨架逐段在位+两句纪律句逐字（R7.2 定稿全文）、消息组文形态与
// 64KB rune 对齐截断、模板拆分先于替换、{{CLI_SESSION_ID}} 可选段缺席语义、
// 环境注入构建（白名单过滤+计算值优先）。

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestBuildPromptSixSegments 断言面：六段骨架逐段在位（R7.3 冻结结构）+两句
// 纪律句逐字（R7.2 定稿全文不得改写）。
func TestBuildPromptSixSegments(t *testing.T) {
	coord := KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x",
		Cwd: `/work/demo`}
	prompt := buildPrompt(coord)

	checks := []struct{ what, substr string }{
		{"段①身份 project", "proj1"},
		{"段①身份 column", "col1"},
		{"段①身份 session", "s1"},
		{"段①身份 role", "executor_x"},
		{"段①工作区路径", `/work/demo`},
		{"段②第一读链 onboarding", "`.aiteam/onboarding.md`「五、接入指引」节"},
		{"段②第一读链 AGENTS", "`AGENTS.md` aiteam 区块"},
		{"段③消费规则 poll", "`poll`"},
		{"段③消费规则 ack", "`ack`"},
		{"段④纪律句①逐字", DisciplineSentinelLine},
		{"段④纪律句②逐字", DisciplineNoResidentLine},
		{"段⑤回归红线脱敏", "输出脱敏（密钥/令牌不落产物）"},
		{"段⑤回归红线禁 push", "禁 push"},
		{"段⑤回归红线禁发布面", "禁发布面操作"},
		{"段⑥回执契约 send", "`send --to-role controller`"},
		{"段⑥回执契约连接参数", "AITEAM_SERVER/AITEAM_TOKEN 环境变量已注入"},
		{"段⑥回执契约勿指他址", "勿另配 cli.json 或显式 --server 指他址"},
	}
	for _, c := range checks {
		if !strings.Contains(prompt, c.substr) {
			t.Fatalf("prompt 应含 %s:\n%s", c.what, prompt)
		}
	}
	// 段序冻结：段一~段六标题按序出现。
	order := []string{"一、身份", "二、第一读链", "三、消费规则", "四、纪律句", "五、回归红线", "六、回执契约"}
	last := -1
	for _, h := range order {
		idx := strings.Index(prompt, h)
		if idx < 0 {
			t.Fatalf("prompt 缺段标题 %s", h)
		}
		if idx <= last {
			t.Fatalf("段序应冻结（%s 应在上一段之后）", h)
		}
		last = idx
	}
}

// TestDisciplineLinesVerbatim 纪律句逐字锚（R7.2 定稿全文——与 AC10 模板面
// grep 锚同源，措辞零漂移）。
func TestDisciplineLinesVerbatim(t *testing.T) {
	want1 := "本坐标若入 keeper 管辖（判定见 `.aiteam/keeper-managed.json` 声明文件），哨兵挂载/重挂/顶替全部由 keeper 进程承担，AI 禁动哨兵（禁挂/禁 `--force`/禁杀）；未入管辖按本节其余条目自挂履职。"
	want2 := "无人值守回合内禁挂任何常驻后台任务（watch/长 sleep/开发服务器）——回合内工作必须可退出，处理毕即结束。"
	if DisciplineSentinelLine != want1 {
		t.Fatalf("句①须逐字（R7.2 定稿全文）:\n got  %s\n want %s", DisciplineSentinelLine, want1)
	}
	if DisciplineNoResidentLine != want2 {
		t.Fatalf("句②须逐字（R7.2 定稿全文）:\n got  %s\n want %s", DisciplineNoResidentLine, want2)
	}
}

// TestComposeMessages 消息组文形态：单消息精确格式、多消息 seq 升序+分隔。
func TestComposeMessages(t *testing.T) {
	one := []histMessage{{Seq: 7, Kind: "direct", Level: "normal", Sender: "ctl", Body: "正文一行"}}
	got, truncated := composeMessages(one)
	if truncated {
		t.Fatal("未超限不应置截断")
	}
	want := "[seq=7 kind=direct level=normal from=ctl]\n正文一行"
	if got != want {
		t.Fatalf("单消息组文形态不符:\n got  %q\n want %q", got, want)
	}

	two := []histMessage{
		{Seq: 6, Kind: "direct", Level: "important", Sender: "ctl", Body: "消息六"},
		{Seq: 9, Kind: "chat", Level: "normal", Sender: "s2", Body: "消息九"},
	}
	got, _ = composeMessages(two)
	if strings.Index(got, "[seq=6") > strings.Index(got, "[seq=9") {
		t.Fatalf("组文应按 seq 升序，got:\n%s", got)
	}
	if !strings.Contains(got, "from=s2") || !strings.Contains(got, "level=important") {
		t.Fatalf("组文应带 kind/level/from 注记头，got:\n%s", got)
	}
}

// TestComposeMessagesTruncateRuneAligned 截断边界：64KB 上限+rune 对齐回退。
func TestComposeMessagesTruncateRuneAligned(t *testing.T) {
	// 21846 个「汉」=65538 字节：截断点 65536 落在第 21846 个 rune 中间→回退至 65535。
	msgs := []histMessage{{Seq: 2, Kind: "direct", Level: "normal", Sender: "ctl", Body: strings.Repeat("汉", 21846)}}
	got, truncated := composeMessages(msgs)
	if !truncated {
		t.Fatal("超限应置截断标志")
	}
	if len(got) != 65535 {
		t.Fatalf("截断应回退至 rune 边界（65535 字节），got %d", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatal("截断点不得切碎多字节字符")
	}
	// 边界内不截断：注记头+正文恰好 65536 字节（ASCII）。
	hdr := fmt.Sprintf("[seq=%d kind=%s level=%s from=%s]\n", 2, "direct", "normal", "ctl")
	msgs2 := []histMessage{{Seq: 2, Kind: "direct", Level: "normal", Sender: "ctl",
		Body: strings.Repeat("a", 65536-len(hdr))}}
	got2, truncated2 := composeMessages(msgs2)
	if truncated2 || len(got2) != 65536 {
		t.Fatalf("恰 64KB 不应截断: truncated=%v len=%d（头=%d）", truncated2, len(got2), len(hdr))
	}
}

// TestInstantiateTemplate 模板实例化：拆分先于替换（消息正文含空格/引号/换行
// 整体落单 argv 元素——零转义面）与 {{CLI_SESSION_ID}} 可选段缺席语义。
func TestInstantiateTemplate(t *testing.T) {
	// 拆分先于替换：正文含空格/引号/换行整体落单元素。
	tpl := "exec -p {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}}"
	v := templateValues{
		message:    "第一行\n带 \"引号\" 与 空格 的正文",
		cwd:        `/work demo`, // cwd 含空格同样单元素
		promptFile: `/data/prompt-1.md`,
	}
	argv := instantiateTemplate(tpl, v)
	if len(argv) != 7 {
		t.Fatalf("拆分先于替换：消息正文应整体落单元素（argv 应 7 元素），got %d: %q", len(argv), argv)
	}
	if argv[0] != "exec" || argv[1] != "-p" {
		t.Fatalf("argv 前缀形态不符: %q", argv)
	}
	if argv[2] != v.message {
		t.Fatalf("{{MESSAGE}} 值应整体落单元素:\n got  %q\n want %q", argv[2], v.message)
	}
	if argv[3] != "--cwd" || argv[4] != v.cwd {
		t.Fatalf("{{CWD}} 实例化不符: %q", argv[3:5])
	}
	if argv[5] != "--prompt-file" || argv[6] != v.promptFile {
		t.Fatalf("{{PROMPT_FILE}} 实例化不符: %q", argv[5:7])
	}

	// {{CLI_SESSION_ID}} 缺席（首回合 cli_session_id 恒空）：含该占位符的元素整段丢弃。
	tplResume := "exec -p {{MESSAGE}} --resume {{CLI_SESSION_ID}} --output-format json"
	argvNoID := instantiateTemplate(tplResume, templateValues{message: "m", cliSessionID: ""})
	for _, a := range argvNoID {
		if strings.Contains(a, "--resume") || strings.Contains(a, "{{") {
			t.Fatalf("可选段缺席应整元素丢弃，got: %q", argvNoID)
		}
	}
	if !strings.Contains(strings.Join(argvNoID, " "), "--output-format") {
		t.Fatalf("可选段丢弃不得波及后续元素，got: %q", argvNoID)
	}

	// {{CLI_SESSION_ID}} 在场（续接回合）：正常替换。
	argvResume := instantiateTemplate(tplResume, templateValues{message: "m", cliSessionID: "sess-42"})
	joined := strings.Join(argvResume, " ")
	if !strings.Contains(joined, "--resume sess-42") {
		t.Fatalf("可选段在场应替换，got: %q", argvResume)
	}
}

// TestBuildChildEnv 环境注入构建（白名单过滤+计算值优先+provider 空值不注入）。
func TestBuildChildEnv(t *testing.T) {
	cfg := &KeeperConfig{
		Server: "http://127.0.0.1:1", Token: "unit-token",
		EnvAllowlist:       DefaultEnvAllowlist(),
		ProviderConfigPath: "/cfg/provider.json",
	}
	h := &HitHandler{cfg: cfg, logger: discardLogger()}
	dataDir, homeDir := "/data/coord", "/data/coord/home"

	t.Setenv("UNIT_OUTSIDE_VAR", "leak") // 白名单外
	t.Setenv("TEMP", "unit-temp-value")  // 白名单内系统透传
	t.Setenv("HOME", "real-home-leak")   // 白名单内但计算值覆盖（不透传真实用户目录）

	env := h.buildChildEnv(KeeperTarget{}, dataDir, homeDir)
	get := func(name string) string {
		for _, kv := range env {
			if strings.HasPrefix(kv, name+"=") {
				return strings.TrimPrefix(kv, name+"=")
			}
		}
		return ""
	}
	checks := []struct{ what, got, want string }{
		{"HOME 计算值覆盖", get("HOME"), homeDir},
		{"USERPROFILE 计算值覆盖", get("USERPROFILE"), homeDir},
		{"ZCODE_DATA_BASE_DIR", get("ZCODE_DATA_BASE_DIR"), dataDir},
		{"AITEAM_SERVER", get("AITEAM_SERVER"), cfg.Server},
		{"AITEAM_TOKEN", get("AITEAM_TOKEN"), cfg.Token},
		{"ZCODE_PERSONAL_PROVIDER_CONFIG_FILE", get("ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"), cfg.ProviderConfigPath},
		{"TEMP 系统透传", get("TEMP"), "unit-temp-value"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Fatalf("%s 应为 %q，got %q", c.what, c.want, c.got)
		}
	}
	if get("UNIT_OUTSIDE_VAR") != "" {
		t.Fatal("白名单外变量不得注入")
	}
	if get("AITEAM_BIN") == "" {
		t.Fatal("AITEAM_BIN 应注入 keeper 自身可执行文件")
	}

	// 显式空白名单=零注入（LoadKeeperConfig 显式空数组语义的消费端对齐）：
	// 除零注入外必须返回非 nil 空切片——nil 沿 startTree 契约「nil=继承父环境」
	// 会把 keeper 全量环境透传子进程（P1-1 语义反转）。
	cfgEmpty := &KeeperConfig{Server: "http://127.0.0.1:1", Token: "t", EnvAllowlist: []string{}}
	h2 := &HitHandler{cfg: cfgEmpty, logger: discardLogger()}
	if env2 := h2.buildChildEnv(KeeperTarget{}, dataDir, homeDir); env2 == nil || len(env2) != 0 {
		t.Fatalf("显式空白名单应零注入且返回非 nil 空切片，got %v", env2)
	}

	// provider 配置路径缺席：ZCODE_PERSONAL_PROVIDER_CONFIG_FILE 不注入（杜绝
	// 空值触发执行端回落默认配置位）。
	cfgNoProvider := &KeeperConfig{Server: "s", Token: "t", EnvAllowlist: DefaultEnvAllowlist()}
	h3 := &HitHandler{cfg: cfgNoProvider, logger: discardLogger()}
	env3 := h3.buildChildEnv(KeeperTarget{}, dataDir, homeDir)
	for _, kv := range env3 {
		if strings.HasPrefix(kv, "ZCODE_PERSONAL_PROVIDER_CONFIG_FILE=") {
			t.Fatalf("provider 路径缺席不应注入该变量，got %q", kv)
		}
	}
}

// discardLogger 测试用静默 logger。
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
