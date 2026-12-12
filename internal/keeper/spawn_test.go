package keeper

// spawn_test.go —— 回合执行端 spawn 面测试（b1-spec R4.3~R4.8/AC4+AC5，M-44）：
// 起跑前置位点过滤（部分消费/全消费）、run 时限到点杀进程（AC5）、失败分类
// （parse/非零退出/stdout 空）、64KB 截断（truncated=1 非失败）、环境注入
// （AITEAM 三变量/隔离 HOME/白名单外不透传）。桩执行端基建见 roundstub_test.go。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"aiteam/internal/store"
)

// procGone 原进程已灭判定（重负载鲁棒形态，T5 修稳——全仓 go test ./... 并发
// 下他包进程风暴抢核/pid 复用的确定性观测面）：queryProcInfo 零句柄滞留
// （原 procAlive 的 os.FindProcess 形态每次调用滞留一只句柄，杀后句柄表清理
// 窗口内调用即把僵尸钉成恒真假阳）；已终止僵尸对象（句柄未净）经
// GetExitCodeProcess 终判=死；created 非零时核创建时刻——漂移=pid 已被复用
// 给新进程，同样视为原进程已灭（captureProcCreated 起跑后捕获基线）。
func procGone(pid int, created time.Time) bool {
	info, alive := queryProcInfo(pid)
	if !alive {
		return true
	}
	return !created.IsZero() && !info.createdAt.Equal(created)
}

// waitForProcGone 轮询等进程消失（窗口 30s+间隔 10ms——单包秒级快过、全仓并发
// 下其他包测试抢核时窗口扛得住；仅真失败路径付 30s）。
func waitForProcGone(t *testing.T, pid int) {
	t.Helper()
	waitForProcGoneSince(t, pid, time.Time{})
}

// waitForProcGoneSince 同 waitForProcGone，带创建时刻基线（pid 复用判灭）。
func waitForProcGoneSince(t *testing.T, pid int, created time.Time) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if procGone(pid, created) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pid=%d 应已灭（进程消失断言），30s 内进程对象仍在且创建时刻未漂移", pid)
}

// captureProcCreated 捕获进程创建时刻（waitForProcGoneSince 的 pid 复用判灭
// 基线；进程已死/不可探测=零值，退化为纯消失判定）。
func captureProcCreated(pid int) time.Time {
	info, alive := queryProcInfo(pid)
	if !alive {
		return time.Time{}
	}
	return info.createdAt
}

// TestPreStartFilterConsumed 断言面⑦（AC3 队首起跑前置过滤）：起跑前以位点核
// 消息——已被前序回合消费（seq ≤ 位点值）的不再进 prompt；信箱位点（consumer=
// 角色）与对话位点（chat:session:<id>）两维度分立核验。
func TestPreStartFilterConsumed(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "echo",
		targets:     []KeeperTarget{c},
		preRegister: []store.KeeperRunInput{baselinePreRun(c, 4)}, // 基线=4：5/6/7 全可跑类
	})
	coord := env.targets[0]

	env.srv.seed(
		roundMsg{Seq: 5, Body: "已消费消息五", Kind: "direct"},
		roundMsg{Seq: 6, Body: "已消费消息六", Kind: "direct"},
		roundMsg{Seq: 7, Body: "未消费消息七", Kind: "direct"},
		roundMsg{Seq: 8, Body: "已消费对话八", Kind: "chat"},
	)
	ids, err := env.h.resolveCoordIDs(coord)
	if err != nil {
		t.Fatalf("解析坐标 ID 失败: %v", err)
	}
	env.seedMailboxPosition(coord.Role, 6)   // 信箱位点=6（consumer=角色）：seq 5/6 已消费
	env.seedDialogPosition(ids.sessionID, 8) // 对话位点=8（chat:session:<id>）：seq 8 已消费

	env.hit(coord, 5, 6, 7, 8)
	row := env.lastRunRow(coord)
	row = env.waitForRunState(row.ID, "done")

	echo := parseEchoPayload(t, row.Stdout)
	msg := echoMessage(echo)
	if !strings.Contains(msg, "未消费消息七") || !strings.Contains(msg, "[seq=7") {
		t.Fatalf("prompt 消息应仅含未消费 seq=7，got: %s", msg)
	}
	for _, banned := range []string{"已消费消息五", "已消费消息六", "已消费对话八", "[seq=5", "[seq=6", "[seq=8"} {
		if strings.Contains(msg, banned) {
			t.Fatalf("已消费消息不得进 prompt（%q 不应出现），got: %s", banned, msg)
		}
	}
	// 消息 kind 经历史接口取原文获得（WatchHit 摘要无 kind 权威面）——
	// 断言读信请求走历史接口区间形态。
	reqs := env.srv.requestLog()
	if len(reqs) == 0 {
		t.Fatal("应有历史接口读信请求")
	}
}

// TestPreStartFilterAllConsumed 断言面⑦补形：全已消费=skipped（consumed）零 spawn。
func TestPreStartFilterAllConsumed(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "echo",
		targets:     []KeeperTarget{c},
		preRegister: []store.KeeperRunInput{baselinePreRun(c, 4)},
	})

	env.srv.seed(roundMsg{Seq: 5, Body: "全消费消息五"})
	env.seedMailboxPosition(env.targets[0].Role, 7) // 位点=7 ≥ 5：全已消费

	env.hit(env.targets[0], 5)
	row := env.lastRunRow(env.targets[0])
	row = env.waitForRunState(row.ID, "skipped")

	if row.SkippedReason != "consumed" {
		t.Fatalf("全已消费应 skipped(consumed)，got %q", row.SkippedReason)
	}
	if row.PID != 0 || row.StartedAt != "" {
		t.Fatalf("全消费跳过不应起跑: pid=%d started_at=%q", row.PID, row.StartedAt)
	}
}

// TestRunTimeout 断言面⑧（AC5）：run 时限到点→杀进程（failed 超时分类）+
// 子进程消失（无孤儿）。kill 接口位=T5 杀树替换点，本任务断言根进程被杀。
func TestRunTimeout(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:              "sleep",
		targets:           []KeeperTarget{c},
		runTimeoutSeconds: 1,
		preRegister:       []store.KeeperRunInput{baselinePreRun(c, 1)},
	})

	env.srv.seed(roundMsg{Seq: 2, Body: "超时回合消息"})
	env.hit(env.targets[0], 2)
	row := env.lastRunRow(env.targets[0])
	// 确定性同步点前置（T3 固化修法方向）：running 行落表=树根 pid 已定——先捕
	// 获创建时刻基线（pid 复用判灭），再等 failed（executeRun Wait 收割完成的
	// 确定性观测点——failed 只在 Wait 返回后落表）。
	row = env.waitForRunState(row.ID, "running")
	pid := int(row.PID)
	if pid <= 0 {
		t.Fatalf("running 行应带树根 pid，got %d", pid)
	}
	created := captureProcCreated(pid)
	row = env.waitForRunState(row.ID, "failed")

	if row.FailReason != "超时" {
		t.Fatalf("时限到点应 failed(超时)，got %q", row.FailReason)
	}
	if row.PID <= 0 {
		t.Fatalf("超时失败行应带树根 pid，got %d", row.PID)
	}
	waitForProcGoneSince(t, int(row.PID), created)
	if row.StartedAt == "" || row.FinishedAt == "" {
		t.Fatalf("failed 行应带时间序: started=%q finished=%q", row.StartedAt, row.FinishedAt)
	}
}

// TestFailureClasses 断言面⑨：parse/非零退出/stdout 空→failed 对应分类，
// stdout/stderr 落档留痕（官方手册口径：异常路径可能只有 stderr）。
func TestFailureClasses(t *testing.T) {
	cases := []struct {
		name     string
		mode     string
		wantFail string
		checkOut func(t *testing.T, row store.KeeperRun)
	}{
		{
			name:     "parse_非JSON_stdout",
			mode:     "badjson",
			wantFail: "parse",
			checkOut: func(t *testing.T, row store.KeeperRun) {
				if !strings.Contains(row.Stdout, "这不是 JSON 输出") {
					t.Fatalf("parse 失败行应落档 stdout，got: %s", row.Stdout)
				}
			},
		},
		{
			name:     "非零退出_stderr落档",
			mode:     "nonzero",
			wantFail: "非零退出",
			checkOut: func(t *testing.T, row store.KeeperRun) {
				if !strings.Contains(row.Stderr, "stub 桩失败输出") {
					t.Fatalf("非零退出行应落档 stderr（异常路径可能只有 stderr），got: %s", row.Stderr)
				}
				if !strings.Contains(row.Stdout, "partial stdout") {
					t.Fatalf("非零退出行应落档 stdout 产物残片，got: %s", row.Stdout)
				}
			},
		},
		{
			name:     "stdout空",
			mode:     "empty",
			wantFail: "stdout 空",
			checkOut: func(t *testing.T, row store.KeeperRun) {
				if row.Stdout != "" {
					t.Fatalf("stdout 空分类行 stdout 应为空，got: %s", row.Stdout)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
			env := newRoundEnv(t, roundEnvOpts{
				mode:        tc.mode,
				targets:     []KeeperTarget{c},
				preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)},
			})
			env.srv.seed(roundMsg{Seq: 2, Body: "失败分类消息"})
			env.hit(env.targets[0], 2)
			row := env.lastRunRow(env.targets[0])
			row = env.waitForRunState(row.ID, "failed")

			if row.FailReason != tc.wantFail {
				t.Fatalf("失败分类应 %q，got %q", tc.wantFail, row.FailReason)
			}
			if row.SkippedReason != "" {
				t.Fatalf("failed 行不应带 skipped 分类，got %q", row.SkippedReason)
			}
			if row.Truncated {
				t.Fatal("失败分类（非截断形态）不应置 truncated")
			}
			tc.checkOut(t, row)
		})
	}
}

// TestMessageTruncation64KB 断言面⑨补形：消息正文 64KB 上限——超限截断置
// truncated 独立标志（成功回合也可截断，非失败），截断点 rune 对齐。
func TestMessageTruncation64KB(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "echo",
		targets:     []KeeperTarget{c},
		preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)},
	})
	// 多字节正文 120KB：截断点落在 rune 中间时回退对齐（truncateUTF8 语义）。
	env.srv.seed(roundMsg{Seq: 2, Body: strings.Repeat("汉", 40000)})

	env.hit(env.targets[0], 2)
	row := env.lastRunRow(env.targets[0])
	row = env.waitForRunState(row.ID, "done")

	if !row.Truncated {
		t.Fatal("超限消息应置 truncated=1（非失败分类）")
	}
	if row.FailReason != "" || row.SkippedReason != "" {
		t.Fatalf("截断是成功回合形态: fail=%q skip=%q", row.FailReason, row.SkippedReason)
	}
	echo := parseEchoPayload(t, row.Stdout)
	msg := echoMessage(echo)
	if len(msg) > 64*1024 {
		t.Fatalf("{{MESSAGE}} 值应截断至 ≤64KB，got %d 字节", len(msg))
	}
	if !utf8.ValidString(msg) {
		t.Fatal("截断点应回退至 rune 起始（不得切碎多字节字符）")
	}
}

// TestEnvInjection 断言面⑪：spawn 环境注入——AITEAM 三变量在且值正确、
// HOME/USERPROFILE=坐标隔离目录（非透传真实用户目录）、DATA 目录=坐标派生位、
// provider 配置路径=cfg 值、白名单外变量零透传、白名单内系统变量透传。
func TestEnvInjection(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	providerPath := filepath.Join(t.TempDir(), "provider.json")
	if err := os.WriteFile(providerPath, []byte("{}"), 0o644); err != nil {
		t.Fatalf("建 provider 桩配置失败: %v", err)
	}
	env := newRoundEnv(t, roundEnvOpts{
		mode:           "echo",
		targets:        []KeeperTarget{c},
		providerConfig: providerPath,
		extraAllowlist: []string{"AITEAM_KEEPER_TEST_PASSTHRU"},
		preRegister:    []store.KeeperRunInput{baselinePreRun(c, 1)},
	})
	// 白名单内透传变量与白名单外泄漏哨兵（测试进程环境→allowlist 过滤面）。
	t.Setenv("AITEAM_KEEPER_TEST_PASSTHRU", "passthru-value")
	t.Setenv("AITEAM_KEEPER_TEST_OUTSIDE", "must-not-leak")

	env.srv.seed(roundMsg{Seq: 2, Body: "环境注入消息"})
	env.hit(env.targets[0], 2)
	row := env.lastRunRow(env.targets[0])
	row = env.waitForRunState(row.ID, "done")

	echo := parseEchoPayload(t, row.Stdout)
	got := func(name string) string { return echo.Env[name] }
	bin, _ := os.Executable()
	wantHome := filepath.Join(env.coordDataDir(env.targets[0]), "home")

	assertions := []struct{ what, got, want string }{
		{"AITEAM_SERVER", got("AITEAM_SERVER"), env.cfg.Server},
		{"AITEAM_TOKEN", got("AITEAM_TOKEN"), env.cfg.Token},
		{"AITEAM_BIN", got("AITEAM_BIN"), bin},
		{"HOME 隔离目录", got("HOME"), wantHome},
		{"USERPROFILE 隔离目录", got("USERPROFILE"), wantHome},
		{"ZCODE_DATA_BASE_DIR", got("ZCODE_DATA_BASE_DIR"), env.coordDataDir(env.targets[0])},
		{"ZCODE_PERSONAL_PROVIDER_CONFIG_FILE", got("ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"), providerPath},
		{"白名单内透传变量", got("AITEAM_KEEPER_TEST_PASSTHRU"), "passthru-value"},
	}
	for _, a := range assertions {
		if a.got != a.want {
			t.Fatalf("%s 应为 %q，got %q", a.what, a.want, a.got)
		}
	}
	if _, present := echo.Env["AITEAM_KEEPER_TEST_OUTSIDE"]; present {
		t.Fatalf("白名单外变量不得透传子进程: AITEAM_KEEPER_TEST_OUTSIDE=%q", got("AITEAM_KEEPER_TEST_OUTSIDE"))
	}
	if _, present := echo.Env["PATH"]; !present {
		t.Fatal("白名单内系统变量 PATH 应透传")
	}
	if home := got("HOME"); home == osUserHomeDir(t) {
		t.Fatalf("HOME 应为坐标隔离目录，不得透传真实用户目录: %s", home)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// v0.5-b3 审查修复批 T1（P1-1/P2-5/P2-4）：空白名单零注入贯通 spawn 面、
// fail_reason 分类值契约+明细限长脱敏、历史响应上限对齐服务端真实上限。
// ─────────────────────────────────────────────────────────────────────────────

// TestEmptyAllowlistSpawnZeroEnv P1-1 集成级断言：显式 "env_allowlist": []
// （config.go 契约「显式空=不注入任何环境变量」）下走 executeRun 全链 spawn
// echo 桩——子进程环境必须为空。缺陷形态：buildChildEnv 返回 nil 沿 startTree
// 「nil=继承父环境」契约把 keeper 全量环境透传子进程（服务账户密钥全量进 yolo
// 档无人值守回合，HOME/USERPROFILE/DATA 三个计算值同时失效）。
func TestEmptyAllowlistSpawnZeroEnv(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "echo",
		targets:     []KeeperTarget{c},
		preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)},
	})
	// 显式空数组（LoadKeeperConfig 显式空数组保留语义的直写形态）——env.cfg 即
	// handler 持有的同一指针，命中前回写生效（TestResumeInjection 同法）。
	env.cfg.EnvAllowlist = []string{}
	// 泄漏哨兵：缺陷形态下随 keeper 全量环境进子进程（白名单面无论内外）。
	t.Setenv("AITEAM_KEEPER_TEST_OUTSIDE", "must-not-leak")

	env.srv.seed(roundMsg{Seq: 2, Body: "空白名单环境消息"})
	env.hit(env.targets[0], 2)
	row := env.lastRunRow(env.targets[0])
	row = env.waitForRunState(row.ID, "done")

	echo := parseEchoPayload(t, row.Stdout)
	if len(echo.Env) != 0 {
		t.Fatalf("显式空白名单子进程环境应为空（零注入），got %d 个变量: %v",
			len(echo.Env), echo.Env)
	}
	if _, present := echo.Env["AITEAM_KEEPER_TEST_OUTSIDE"]; present {
		t.Fatal("keeper 环境变量不得透传空白名单子进程")
	}
}

// TestFailReasonSpawnDetailNoArgv P2-5 断言：spawn 失败时 fail_reason 只存分类
// 值，明细（stderr 通道落库+日志）只含 argv 摘要（argv[0]+参数个数）与 err——
// 消息正文（最多 64KB）与模板固定参数零输出（脱敏面：--api-key 类模板参数禁
// 明文落库落日志），且明细限长 ≤2KB。注入形态=超长 ASCII 正文超 Windows
// CreateProcess 命令行 32767 上限必炸 spawn（ledger 已实测的确定性形态）。
func TestFailReasonSpawnDetailNoArgv(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("spawn 失败注入形态依赖 Windows CreateProcess 32767 命令行上限")
	}
	const failDetailCap = 2048 // 明细限长裁量值（P2-5：合理上限自裁量 2KB）
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "ok",
		targets:     []KeeperTarget{c},
		preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)},
	})
	// 41KB 级 ASCII 正文（<64KB 不触发截断、>32767 命令行上限必炸 spawn）——
	// SECRET_MARKER_ 唯一锚+长 'a' 串双观测面（argv0=测试二进制路径含 aiteam
	// 字样，长 'a' 串防路径子串误判）。
	body := "SECRET_MARKER_" + strings.Repeat("a", 40*1024)
	env.srv.seed(roundMsg{Seq: 2, Body: body})

	env.hit(env.targets[0], 2)
	row := env.lastRunRow(env.targets[0])
	row = env.waitForRunState(row.ID, "failed")

	if row.FailReason != FailSpawn {
		t.Fatalf("fail_reason 应为分类值 %q（R5.1 按分类值精确匹配面），got %q", FailSpawn, row.FailReason)
	}
	if strings.Contains(row.Stderr, "SECRET_MARKER_") || strings.Contains(row.Stderr, strings.Repeat("a", 200)) {
		t.Fatalf("spawn 失败明细不得含消息正文/全量 argv（脱敏面），got: %s", truncateForTest(row.Stderr, 512))
	}
	if len(row.Stderr) > failDetailCap {
		t.Fatalf("spawn 失败明细应限长 ≤%d 字节，got %d", failDetailCap, len(row.Stderr))
	}
	if !strings.Contains(row.Stderr, "argv0=") || !strings.Contains(row.Stderr, "argc=") {
		t.Fatalf("spawn 失败明细应含 argv 摘要（argv0+argc），got: %s", truncateForTest(row.Stderr, 512))
	}
	// 日志面：argv 只打 argv[0] 与参数个数，消息正文零输出。
	logs := env.logBuf.String()
	if strings.Contains(logs, "SECRET_MARKER_") || strings.Contains(logs, strings.Repeat("a", 200)) {
		t.Fatal("spawn 失败日志不得含消息正文（正文元素零输出）")
	}
	if !strings.Contains(logs, "argv0=") || !strings.Contains(logs, "argc=") {
		t.Fatal("spawn 失败日志应含 argv 摘要（argv0+argc）")
	}
}

// TestFailReasonPrecheckClassified P2-5 回归锚：cwd 丢失与可执行文件缺失两分支
// 的 fail_reason 恒分类值+明细限长（诊断路径/可执行名可留痕——非密钥非正文，
// 走 stderr 通道 ≤2KB）。spawn 失败分支的正文泄漏红面由
// TestFailReasonSpawnDetailNoArgv 承担。
func TestFailReasonPrecheckClassified(t *testing.T) {
	const failDetailCap = 2048
	t.Run("cwd丢失_分类值+明细留痕限长", func(t *testing.T) {
		c := KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x",
			Cwd: filepath.Join(t.TempDir(), "no-such-ws")}
		env := newRoundEnv(t, roundEnvOpts{
			mode:        "ok",
			targets:     []KeeperTarget{c},
			preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)},
		})
		env.srv.seed(roundMsg{Seq: 2, Body: "cwd 丢失消息"})
		env.hit(env.targets[0], 2)
		row := env.lastRunRow(env.targets[0])
		row = env.waitForRunState(row.ID, "failed")

		if row.FailReason != FailCwdMissing {
			t.Fatalf("fail_reason 应为分类值 %q，got %q", FailCwdMissing, row.FailReason)
		}
		if len(row.Stderr) > failDetailCap {
			t.Fatalf("cwd 丢失明细应限长 ≤%d 字节，got %d", failDetailCap, len(row.Stderr))
		}
		if !strings.Contains(row.Stderr, c.Cwd) {
			t.Fatalf("cwd 丢失明细应含 cwd 路径留痕（诊断面），got: %s", row.Stderr)
		}
	})
	t.Run("可执行文件缺失_分类值+明细留痕限长", func(t *testing.T) {
		c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
		env := newRoundEnv(t, roundEnvOpts{
			mode:        "ok",
			targets:     []KeeperTarget{c},
			preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)},
		})
		// 模板首 token 不可定位（PATH+PATHEXT 全不命中——确定性缺失形态）。
		const missingExe = "no-such-keeper-executable-xyz"
		env.cfg.CommandTemplate = missingExe + " --message {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}}"
		env.srv.seed(roundMsg{Seq: 2, Body: "可执行缺失消息"})
		env.hit(env.targets[0], 2)
		row := env.lastRunRow(env.targets[0])
		row = env.waitForRunState(row.ID, "failed")

		if row.FailReason != FailExecMissing {
			t.Fatalf("fail_reason 应为分类值 %q，got %q", FailExecMissing, row.FailReason)
		}
		if len(row.Stderr) > failDetailCap {
			t.Fatalf("可执行缺失明细应限长 ≤%d 字节，got %d", failDetailCap, len(row.Stderr))
		}
		if !strings.Contains(row.Stderr, missingExe) {
			t.Fatalf("可执行缺失明细应含可执行名留痕（诊断面），got: %s", row.Stderr)
		}
	})
}

// TestMaxHistRespBytesCoversServerMax P2-4 断言：历史接口响应体读取上限必须
// 容得下服务端满额区间（读信区间 ≤500 条 × 服务端单条正文上限 256KB=
// internal/server/handler_messages_send.go maxMessageBodyBytes）——超出即满额
// 响应被截断、JSON 解析失败、走「保持 queued 不重试」基础设施中断路径。
func TestMaxHistRespBytesCoversServerMax(t *testing.T) {
	floor := 500 * (256 << 10)
	if maxHistRespBytes < floor {
		t.Fatalf("maxHistRespBytes=%d 应 ≥ %d（500×256KB 服务端满额区间形态，P2-4 对齐修正）",
			maxHistRespBytes, floor)
	}
}

// truncateForTest 测试断言输出截断（防超长明细灌满失败日志）。
func truncateForTest(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "…"
}

// osUserHomeDir 测试进程真实用户目录（隔离断言对照面）。
func osUserHomeDir(t *testing.T) string {
	t.Helper()
	h, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("解析真实用户目录失败: %v", err)
	}
	return h
}

// TestFetchMessagesChunked 读信区间分块单测：>500 seq 批次经多次区间请求收敛
// （总请求数最小化倾向——区间形式而非逐条）。
func TestFetchMessagesChunked(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "echo",
		targets:     []KeeperTarget{c},
		preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)},
	})
	// 播种 600 条：单请求 limit=500 装不下，区间分块需 ≥2 请求。
	want := make([]int64, 0, 600)
	for i := int64(2); i <= 601; i++ {
		env.srv.seed(roundMsg{Seq: i, Body: fmt.Sprintf("批量消息%d", i)})
		want = append(want, i)
	}
	got, err := env.h.fetchMessages(env.targets[0], want)
	if err != nil {
		t.Fatalf("分块读信失败: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("分块读信应全量收齐 %d 条，got %d", len(want), len(got))
	}
	for _, seq := range want {
		m, ok := got[seq]
		if !ok || m.Seq != seq {
			t.Fatalf("seq=%d 应收齐", seq)
		}
	}
	// 请求数断言：600 条/500 每请求=2 次区间请求（非逐条 600 次）。
	rangeCalls := 0
	for _, r := range env.srv.requestLog() {
		if strings.Contains(r.Path, "order=asc") {
			rangeCalls++
		}
	}
	if rangeCalls < 2 || rangeCalls > 3 {
		t.Fatalf("600 条区间分块应 2~3 次请求，got %d", rangeCalls)
	}
}

// TestStdoutArchiveShape done 行归档形状补充断言：stdout JSON 可解析且含
// response/sessionId（回执契约 R6 消费面锚）。
func TestStdoutArchiveShape(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "ok",
		targets:     []KeeperTarget{c},
		preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)},
	})
	env.srv.seed(roundMsg{Seq: 2, Body: "归档形状消息"})
	env.hit(env.targets[0], 2)
	row := env.lastRunRow(env.targets[0])
	row = env.waitForRunState(row.ID, "done")

	var out struct {
		Response  string `json:"response"`
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal([]byte(row.Stdout), &out); err != nil {
		t.Fatalf("done 行 stdout 归档应可整体解析为执行端 JSON: %v", err)
	}
	if out.SessionID != row.CliSessionID {
		t.Fatalf("cli_session_id 应取自 stdout JSON sessionId: 归档=%q 落表=%q", out.SessionID, row.CliSessionID)
	}
}

// TestResumeInjection 续接注入（b1-T6，R6/AC9 前置链）：模板含 --resume
// {{CLI_SESSION_ID}} 可选段——首回合（无 done 历史）可选段成对丢弃零 --resume；
// 首回合 done 落 cli_session_id → 第二回合模板实例化含 --resume <id> 成对元素
// （值整元素落位，桩执行端回显 argv 断言）。
func TestResumeInjection(t *testing.T) {
	c := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "echo",
		targets:     []KeeperTarget{c},
		preRegister: []store.KeeperRunInput{baselinePreRun(c, 1)},
	})
	coord := env.targets[0]
	// 模板挂上续接可选段（env.cfg 即 handler 持有的同一指针，命中前回写生效）。
	bin := strings.Fields(env.cfg.CommandTemplate)[0]
	env.cfg.CommandTemplate = fmt.Sprintf(
		`%s -test.run TestRoundStubEntry -- --mode=echo --resume {{CLI_SESSION_ID}} --message {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}}`, bin)

	// 回合①（首起）：无 done 历史 → argv 零 --resume 段（可选段成对丢弃）。
	env.srv.seed(roundMsg{Seq: 2, Body: "首回合消息"})
	env.hit(coord, 2)
	row1 := env.lastRunRow(coord)
	row1 = env.waitForRunState(row1.ID, "done")
	if row1.CliSessionID != "echo-session" {
		t.Fatalf("首回合 done 行应落 cli_session_id=echo-session，got %q", row1.CliSessionID)
	}
	echo1 := parseEchoPayload(t, row1.Stdout)
	for _, a := range echo1.Args {
		if a == "--resume" || strings.Contains(a, "CLI_SESSION_ID") {
			t.Fatalf("首起回合 argv 应零 --resume 段（可选段成对丢弃），got: %q", echo1.Args)
		}
	}

	// 库面佐证：续接源查询取到回合① id（spawn 接线的同源读面）。
	if id, found, err := env.st.LatestCliSessionByCoordinate(coord.Project, coord.Column, coord.Session, coord.Role); err != nil || !found || id != "echo-session" {
		t.Fatalf("LatestCliSessionByCoordinate = (%q, %v, %v)，期望 (echo-session, true, nil)", id, found, err)
	}

	// 回合②（续接）：argv 含 --resume echo-session 成对两元素（值整元素落位）。
	env.srv.seed(roundMsg{Seq: 3, Body: "续接回合消息"})
	env.hit(coord, 3)
	row2 := env.lastRunRow(coord)
	row2 = env.waitForRunState(row2.ID, "done")
	echo2 := parseEchoPayload(t, row2.Stdout)
	hasFlag := slices.Contains(echo2.Args, "--resume")
	if !hasFlag || roundArgValue(echo2.Args, "resume") != "echo-session" {
		t.Fatalf("续接回合 argv 应含 --resume echo-session 成对元素（值整元素落位），got: %q", echo2.Args)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// v0.5-b4 T6：坐标级 CommandTemplateOverride（role 分流模板）——spawn 选模板面。
// ─────────────────────────────────────────────────────────────────────────────

// TestSpawnTemplateOverrideSelection T6 选模板面：带 override 的坐标 spawn 吃
// 覆盖模板（echo 快照 Args 含 override 标记参数），无 override 坐标回落主模板
// （快照无标记）——executor 零感知+controller 收发室分流的机制底座。
func TestSpawnTemplateOverrideSelection(t *testing.T) {
	ctrl := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "controller-A", Role: "controller"})
	exec := withCwd(t, KeeperTarget{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x"})
	env := newRoundEnv(t, roundEnvOpts{
		mode:        "echo",
		targets:     []KeeperTarget{ctrl, exec},
		preRegister: []store.KeeperRunInput{baselinePreRun(ctrl, 1), baselinePreRun(exec, 1)},
	})
	// 主模板=echo 基建模板（newRoundEnv 注入）；controller 坐标 override=同桩
	// echo 模板+override 标记参数——快照 Args 是否含标记即「吃了哪份模板」的判别面。
	bin, _ := os.Executable()
	env.cfg.Targets[0].CommandTemplateOverride = fmt.Sprintf(
		`%s -test.run TestRoundStubEntry -- --mode=echo --override-marker=ctrl-relay -p {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}}`, bin)

	for i, coord := range []KeeperTarget{ctrl, exec} {
		env.srv.seed(roundMsg{Seq: int64(i + 2), Body: fmt.Sprintf("role 分流消息 %d", i)})
		env.hit(coord, int64(i+2))
	}
	for i, coord := range []KeeperTarget{ctrl, exec} {
		row := env.lastRunRow(coord)
		row = env.waitForRunState(row.ID, "done")
		echo := parseEchoPayload(t, row.Stdout)
		hasMarker := slices.ContainsFunc(echo.Args, func(a string) bool { return a == "--override-marker=ctrl-relay" })
		if i == 0 { // controller：吃 override
			if !hasMarker {
				t.Fatalf("controller 坐标应吃 override 模板（快照 Args 缺 override 标记）: %v", echo.Args)
			}
		} else { // executor：回落主模板
			if hasMarker {
				t.Fatalf("executor 坐标应回落主模板（快照 Args 不应含 override 标记）: %v", echo.Args)
			}
		}
	}
}
