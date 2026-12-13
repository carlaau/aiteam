package cli

import (
	"context"
	"strings"
	"testing"
)

// M-55（task-target-register T1/T3 CLI 面）：role register/list 命令族+send
// --allow-new flag。桩=startRegTestServer（真 server 全链路——双闸新语义在
// CLI 端到端可观测）；桩域 management/c01 无预登记格（send 身份 role=controller
// 走豁免，投递目标格天然未登记=拒绝/强投两面齐备）。

// TestRoleRegisterAndList 登记三态 CLI 面：新建 `OK role=X id=N` → 幂等重放
// `OK role=X id=N (already registered)` → role list 一行一格。
func TestRoleRegisterAndList(t *testing.T) {
	addr := startRegTestServer(t)
	ctx := context.Background()

	// 新建：输出 OK role=executor_B id=N。
	stdout, _ := runWantCode(t, "role register 新建", 0, func() int {
		return runRoleRegister(ctx, []string{
			"--project", regAuthProject, "--column", regAuthColumn,
			"--session", regAuthSession, "--role", "executor_B",
		}, addr)
	})
	if !strings.Contains(stdout, "OK role=executor_B id=") {
		t.Errorf("role register 输出 = %q，期望含 OK role=executor_B id=N", stdout)
	}

	// 幂等重放：already registered（服务端 200 幂等回显）。
	stdout, _ = runWantCode(t, "role register 幂等", 0, func() int {
		return runRoleRegister(ctx, []string{
			"--project", regAuthProject, "--column", regAuthColumn,
			"--session", regAuthSession, "--role", "executor_B",
		}, addr)
	})
	if !strings.Contains(stdout, "already registered") {
		t.Errorf("role register 幂等输出 = %q，期望含 already registered", stdout)
	}

	// role list：一行一格 role session created_at。
	stdout, _ = runWantCode(t, "role list", 0, func() int {
		return runRoleList(ctx, []string{
			"--project", regAuthProject, "--column", regAuthColumn,
			"--session", regAuthSession, "--role", regAuthRole,
		}, addr)
	})
	if !strings.Contains(stdout, "executor_B") {
		t.Errorf("role list 输出 = %q，期望含 executor_B 行", stdout)
	}
}

// TestRoleRegisterMissingRole 本地校验：缺 --role 用法错误退 2（不发请求）。
func TestRoleRegisterMissingRole(t *testing.T) {
	addr := startRegTestServer(t)
	_, stderr := runWantCode(t, "role register 缺 --role", 2, func() int {
		return runRoleRegister(context.Background(), []string{
			"--project", regAuthProject, "--column", regAuthColumn,
			"--session", regAuthSession,
		}, addr)
	})
	if !strings.Contains(stderr, "--role") {
		t.Errorf("缺 --role stderr = %q，期望提示 --role", stderr)
	}
}

// TestRoleRegisterInvalidRole 形态闸透传：executor-B（- 前缀形态，三形态外）→
// 服务端 400 invalid_role 透传退 4。
func TestRoleRegisterInvalidRole(t *testing.T) {
	addr := startRegTestServer(t)
	_, stderr := runWantCode(t, "role register 形态外", 4, func() int {
		return runRoleRegister(context.Background(), []string{
			"--project", regAuthProject, "--column", regAuthColumn,
			"--session", regAuthSession, "--role", "executor-B",
		}, addr)
	})
	if !strings.Contains(stderr, "invalid_role") {
		t.Errorf("形态外 stderr = %q，期望含 invalid_role", stderr)
	}
}

// TestSendAllowNewFlag 投递端 CLI 面（对家实案场景）：--to-role executor-A
// （- 形态错名）默认 404 target_not_found+近邻候选透传退 4；--allow-new 显式
// 强投放行退 0。
func TestSendAllowNewFlag(t *testing.T) {
	addr := startRegTestServer(t)
	ctx := context.Background()

	// 拒绝面：executor-A 未登记 → target_not_found+候选 executor 形近提示（桩域
	// c01 栏登记的默认格 executor 由本测试先行登记——先登记 executor 再投 executor-A
	// 使变体命中可断言）。
	if code := runRoleRegister(ctx, []string{
		"--project", regAuthProject, "--column", regAuthColumn,
		"--session", regAuthSession, "--role", "executor",
	}, addr); code != 0 {
		t.Fatalf("夹具登记 executor 失败: code=%d", code)
	}
	_, stderr := runWantCode(t, "send 错名形态拒投", 4, func() int {
		return runSend(ctx, []string{
			"--project", regAuthProject, "--column", regAuthColumn,
			"--session", regAuthSession, "--role", regAuthRole,
			"--to-role", "executor-A", "--body", "对家实案形态错", "--no-mirror",
		}, addr)
	})
	if !strings.Contains(stderr, "target_not_found") || !strings.Contains(stderr, "executor") {
		t.Errorf("错名拒投 stderr = %q，期望含 target_not_found+形近候选", stderr)
	}

	// 强投面：--allow-new 放行退 0（显式新建格不猜不回退）。
	runWantCode(t, "send --allow-new 强投", 0, func() int {
		return runSend(ctx, []string{
			"--project", regAuthProject, "--column", regAuthColumn,
			"--session", regAuthSession, "--role", regAuthRole,
			"--to-role", "executor-A", "--allow-new", "--body", "显式强投", "--no-mirror",
		}, addr)
	})
}
