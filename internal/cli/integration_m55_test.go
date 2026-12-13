package cli

import (
	"context"
	"strings"
	"testing"
)

// M-55 E2E 全幕（task-target-register T5）：预登记制门对门闭环七步——
// ①总控 role register 预派格 ②执行者错名声明被拒（4xx 附清单教学）
// ③正名声明过 ④总控错名投递被拒（4xx 附近邻候选 -/_ 变体指认）
// ⑤正投过 ⑥allow-new 显式强投过 ⑦存量格回归放行（零打断幕）。
// 全链 CLI 命令函数真链（startRegTestServer 真 server+真 store）——错误文案/
// 退出码/stderr 教学面端到端可观测。

func TestIntegrationM55TargetRegisterFullChain(t *testing.T) {
	addr := startRegTestServer(t)
	ctx := context.Background()
	controller := regIdentityArgs() // management/c01/cli-test-session/controller（豁免身份）

	// ① 总控预派格：role register executor_new。
	stdout, _ := runWantCode(t, "①role register", 0, func() int {
		return runRoleRegister(ctx, append(controller, "--role", "executor_new"), addr)
	})
	if !strings.Contains(stdout, "OK role=executor_new id=") {
		t.Errorf("①登记输出 = %q，期望 OK role=executor_new id=N", stdout)
	}

	// ② 执行者错名声明被拒：executor_x（未登记新 role）身份声明 → CLI 退 4+
	// stderr 含 role_not_registered+格清单教学句。
	_, stderr := runWantCode(t, "②错名声明被拒", 4, func() int {
		return runPoll(ctx, identityArgsAs("executor-x-sess", "executor_x"), addr)
	})
	for _, want := range []string{"role_not_registered", "role register", "executor"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("②拒绝 stderr = %q，期望含 %q", stderr, want)
		}
	}

	// ③ 正名声明过：executor_new 身份 poll 探针（声明链 upsert 成功）。
	runWantCode(t, "③正名声明过", 0, func() int {
		return runPoll(ctx, identityArgsAs("new-executor-sess", "executor_new"), addr)
	})

	// ④ 总控错名投递被拒：--to-role executor_nEw（- 形态变体）→ 退 4+
	// target_not_found+形近候选 executor_new 指认。
	_, stderr = runWantCode(t, "④错名投递被拒", 4, func() int {
		return runSend(ctx, append(controller,
			"--to-role", "executor-nEw", "--body", "形态错投递", "--no-mirror"), addr)
	})
	if !strings.Contains(stderr, "target_not_found") {
		t.Errorf("④投递拒 stderr = %q，期望含 target_not_found", stderr)
	}
	if !strings.Contains(stderr, "executor_new") {
		t.Errorf("④投递拒 stderr = %q，期望附近邻候选 executor_new（-/_ 归一变体命中）", stderr)
	}

	// ⑤ 正投过：--to-role executor_new → 201 退 0。
	runWantCode(t, "⑤正投过", 0, func() int {
		return runSend(ctx, append(controller,
			"--to-role", "executor_new", "--body", "正名投递", "--no-mirror"), addr)
	})

	// ⑥ allow-new 显式强投过：--to-role executor_brand（全新格）+--allow-new → 退 0。
	runWantCode(t, "⑥allow-new 强投过", 0, func() int {
		return runSend(ctx, append(controller,
			"--to-role", "executor_brand", "--allow-new", "--body", "显式强投", "--no-mirror"), addr)
	})

	// ⑦ 存量格回归放行（零打断幕）：executor@c01 桩域预登记格+历史 sessions 行
	// 双轨命中——send --to-role executor 照常投递。
	runWantCode(t, "⑦存量格投递放行", 0, func() int {
		return runSend(ctx, append(controller,
			"--to-role", "executor", "--body", "存量格回归", "--no-mirror"), addr)
	})

	// 全幕落库对账：⑤⑥⑦ 三条 direct 落 messages（①②③④ 零落库）。
	hist := integHistory(t, addr, regAuthProject, regAuthColumn, regAuthSession, regAuthRole, nil)
	if got := len(hist); got < 3 {
		t.Errorf("全幕后历史行数 = %d，期望 ≥3（⑤⑥⑦ 各一条）", got)
	}
}
