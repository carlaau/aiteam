package cli

import (
	"context"
	"strings"
	"testing"

	"aiteam/internal/store"
)

// M-58 会话行预注册制 E2E 九幕（task-session-register T5）：窗=总控预注册白名单
// 制——两道闸（声明端窗名闸 ②′′+登记端一格一人）门对门闭环+存量双轨零打断
// （T3）+空栏 bootstrap 缝+agent_conflict 兜底回归+roles 豁免回归。全链 CLI 命
// 令函数真链（startRegTestServerST 真 server+真 store），错误文案/退出码端到端
// 可观测。
func TestIntegrationM58SessionRegisterFullChain(t *testing.T) {
	addr, st := startRegTestServerST(t)
	ctx := context.Background()

	// 幕1 预登记窗上线放行：role register --session executor-m58 → 声明窗名走闸
	// 放行（registry.session 命中，sessions 首插=白名单内首建）。
	runWantCode(t, "幕1 role register --session", 0, func() int {
		return runRoleRegister(ctx,
			integArgs(regAuthProject, regAuthColumn, "executor-m58", "executor"), addr)
	})
	runWantCode(t, "幕1 声明放行", 0, func() int {
		return runPoll(ctx, integArgs(regAuthProject, regAuthColumn, "executor-m58", "executor"), addr)
	})

	// 幕2 未登记窗名拦：同 role 换新窗名 executor-m58x → 404 session_not_registered
	// +教学句（register --session 指引+现有窗名提示）。
	_, stderr := runWantCode(t, "幕2 未登记窗名拦", 4, func() int {
		return runPoll(ctx, integArgs(regAuthProject, regAuthColumn, "executor-m58x", "executor"), addr)
	})
	for _, want := range []string{"session_not_registered", "role register", "--session", "executor-m58"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("幕2 拒绝 stderr = %q，期望含 %q", stderr, want)
		}
	}

	// 幕3 换名拦+幕4 重开窗放行：executor-m58 同名二声明放行（白名单幂等）——
	// 幕2 已证换名拦，此处锚重开窗零打断。
	runWantCode(t, "幕4 重开窗同名放行", 0, func() int {
		return runPoll(ctx, integArgs(regAuthProject, regAuthColumn, "executor-m58", "executor"), addr)
	})

	// 幕5 二窗名 register 拒：同 role 已绑 executor-m58 再绑 executor-m58x →
	// 409 session_window_taken+一格一人教学句。
	_, stderr = runWantCode(t, "幕5 二窗名 register 拒", 4, func() int {
		return runRoleRegister(ctx,
			integArgs(regAuthProject, regAuthColumn, "executor-m58x", "executor"), addr)
	})
	if !strings.Contains(stderr, "session_window_taken") || !strings.Contains(stderr, "executor-m58") {
		t.Errorf("幕5 拒绝 stderr = %q，期望 session_window_taken+现有窗名提示", stderr)
	}

	// 幕6 存量行放行（T3 双轨零打断）：store 直插历史行（模拟升级前存量窗）→
	// 同窗名声明照常放行（sessions.name 白名单命中）。
	var projID, colID int64
	if err := st.DB.QueryRow(`SELECT id FROM projects WHERE code = ?`, regAuthProject).Scan(&projID); err != nil {
		t.Fatalf("幕6 查项目 id 失败: %v", err)
	}
	if err := st.DB.QueryRow(`SELECT id FROM columns WHERE project_id = ? AND code = ?`,
		projID, regAuthColumn).Scan(&colID); err != nil {
		t.Fatalf("幕6 查栏目 id 失败: %v", err)
	}
	if _, err := st.DB.Exec(`INSERT INTO sessions (project_id, column_id, name, role, last_seen_at, created_at)
		VALUES (?, ?, 'legacy-m58', 'executor', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		projID, colID); err != nil {
		t.Fatalf("幕6 存量行夹具失败: %v", err)
	}
	runWantCode(t, "幕6 存量窗放行", 0, func() int {
		return runPoll(ctx, integArgs(regAuthProject, regAuthColumn, "legacy-m58", "executor"), addr)
	})

	// 幕7 空栏 controller bootstrap：全新空栏（独立项目域）controller 首声明放行
	// （空栏缝）+缝后 executor 声明仍拦（缝不外溢）。
	addr2, st2 := startRegTestServerST(t)
	if _, err := st2.CreateProject(store.Project{Code: "m58-empty", Name: "M-58 空栏域"}); err != nil {
		t.Fatalf("幕7 建项目失败: %v", err)
	}
	if _, _, err := st2.CreateColumnWithAudit("m58-empty", store.Column{Code: "c01", Name: "空栏"},
		store.AuditEntry{Action: store.AuditColumnRegister, Detail: "{}"}); err != nil {
		t.Fatalf("幕7 建栏目失败: %v", err)
	}
	runWantCode(t, "幕7 空栏 controller 缝放行", 0, func() int {
		return runPoll(ctx, integArgs("m58-empty", "c01", "controller-main", "controller"), addr2)
	})
	_, stderr = runWantCode(t, "幕7 executor 声明仍拦", 4, func() int {
		return runPoll(ctx, integArgs("m58-empty", "c01", "anyone", "executor"), addr2)
	})
	if !strings.Contains(stderr, "role_not_registered") {
		t.Errorf("幕7 executor 拒绝 stderr = %q，期望 role_not_registered（缝不外溢）", stderr)
	}

	// 幕8 agent_conflict 兜底回归：同格（executor）两活窗（executor-m58 幕1+
	// legacy-m58 幕6，均 role=executor 且 poll 后心跳活）→ direct 定向 409 兜底
	// 保留（闸后理论不触发，红线 3 回归锚）。
	_, stderr = runWantCode(t, "幕8 agent_conflict 透传", 4, func() int {
		return runSend(ctx, append(integArgs(regAuthProject, regAuthColumn, "controller-A", "controller"),
			"--to-role", "executor", "--body", "幕8 定向", "--no-mirror"), addr)
	})
	if !strings.Contains(stderr, "agent_conflict") {
		t.Errorf("幕8 stderr = %q，期望 agent_conflict 兜底保留", stderr)
	}

	// 幕9 roles 端点豁免回归：roles POST 缺身份头照常 201（bootstrap 通道不受
	// 声明闸波及——完全豁免红线 3）。空格 executor_w9x 登记走通即豁免在。
	runWantCode(t, "幕9 roles 豁免回归", 0, func() int {
		return runRoleRegister(ctx,
			integArgs(regAuthProject, regAuthColumn, "w9x-window", "executor_w9x"), addr)
	})
}
