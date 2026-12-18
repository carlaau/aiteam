package store

import (
	"errors"
	"testing"
)

// M-55（task-target-register T1）：role_registry 预登记表 CRUD 与双轨判存。
// 「该 role 在该栏从未出现」判定源=role_registry（预登记清单，总控=户籍警）∪
// sessions（存量历史）双轨（任务书方案 c 定案）：存量 sessions 不自动转预登记，
// 历史出现即幂等放行——错名新格根治增量（registry∪sessions 皆无才拒）+存量平滑
// 零打断。迁移 v6 落表（发布后整表增补走迁移数组面，v5 keeper_runs 惯例，不入
// schema.sql——v1 冻结基线存量库永不重跑）。

// roleRegFixture 项目+栏目夹具（role_registry 域专用：proj-a/05 一组+异栏 06 一组）。
func roleRegFixture(t *testing.T, s *Store) (projectID, col05, col06 int64) {
	t.Helper()
	t0 := tsOffset(0)
	mustLastInsertID := func(what, query string, args ...any) int64 {
		t.Helper()
		res, err := s.DB.Exec(query, args...)
		if err != nil {
			t.Fatalf("插入 %s 夹具失败: %v", what, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("读取 %s 自增 id 失败: %v", what, err)
		}
		return id
	}
	projectID = mustLastInsertID("projects",
		`INSERT INTO projects (code, name, created_at, updated_at) VALUES ('proj-a', '项目A', ?, ?)`, t0, t0)
	col05 = mustLastInsertID("columns",
		`INSERT INTO columns (project_id, code, name, created_at, updated_at) VALUES (?, '05', '栏目05', ?, ?)`,
		projectID, t0, t0)
	col06 = mustLastInsertID("columns",
		`INSERT INTO columns (project_id, code, name, created_at, updated_at) VALUES (?, '06', '栏目06', ?, ?)`,
		projectID, t0, t0)
	return projectID, col05, col06
}

// TestRegisterRoleThreeStates 登记三态：新建 created=true 落行；同键重复登记
// 幂等（created=false 返回既有行——预登记无害重放）；role list 可见。
func TestRegisterRoleThreeStates(t *testing.T) {
	s := openTemp(t)
	projectID, col05, _ := roleRegFixture(t, s)

	first, created, err := s.RegisterRole(projectID, col05, "executor_B", "executor-b-1", tsOffset(0))
	if err != nil {
		t.Fatalf("首次登记失败: %v", err)
	}
	if !created || first.ID <= 0 {
		t.Fatalf("首次登记 = (id=%d, created=%v)，期望新行 created=true", first.ID, created)
	}
	if first.Role != "executor_B" || first.Session != "executor-b-1" {
		t.Errorf("首登行 = %+v，字段回显失配", first)
	}

	again, created, err := s.RegisterRole(projectID, col05, "executor_B", "executor-b-2", tsOffset(5))
	if err != nil {
		t.Fatalf("重复登记失败: %v", err)
	}
	if created {
		t.Errorf("重复登记 created=%v，期望幂等 false", created)
	}
	if again.ID != first.ID {
		t.Errorf("重复登记 id=%d，期望既有 id=%d（幂等不新插）", again.ID, first.ID)
	}
	if again.Session != "executor-b-1" {
		t.Errorf("重复登记 session=%q，期望保留首登值 %q（幂等零写）", again.Session, first.Session)
	}

	rows, err := s.ListRoleRegistry(projectID, col05)
	if err != nil {
		t.Fatalf("清单查询失败: %v", err)
	}
	if len(rows) != 1 || rows[0].Role != "executor_B" {
		t.Errorf("清单 = %+v，期望恰一行 executor_B", rows)
	}
}

// TestRegisterRoleValidatesFK 登记解析前置：project/column id 不存在=约束面
// （handler 先行解析 404，store 层 FK 兜底拒）。
func TestRegisterRoleValidatesFK(t *testing.T) {
	s := openTemp(t)
	projectID, col05, _ := roleRegFixture(t, s)

	if _, _, err := s.RegisterRole(projectID+999, col05, "executor_X", "", tsOffset(0)); err == nil {
		t.Errorf("幽灵 project 登记应拒（FK 兜底），得到 nil")
	}
	if _, _, err := s.RegisterRole(projectID, col05+999, "executor_X", "", tsOffset(0)); err == nil {
		t.Errorf("幽灵 column 登记应拒（FK 兜底），得到 nil")
	}
}

// TestRoleKnownDualTrack 双轨判存（方案 c 核心）：registry 命中=true（预登记）；
// sessions 存量历史命中=true（零打断回归幕的 store 基元）；双轨皆无=false（错名
// 新格拒投判定源）；同栏异 role/异栏同 role 均=false（格域精确不外溢）。
func TestRoleKnownDualTrack(t *testing.T) {
	s := openTemp(t)
	projectID, col05, col06 := roleRegFixture(t, s)

	// 存量会话（role=executor_A@05——升级前既有格，不自动转预登记）。
	if _, err := s.UpsertSession(projectID, col05, "sess-a", "executor_A"); err != nil {
		t.Fatalf("存量会话夹具失败: %v", err)
	}
	// 预登记（role=executor_B@05——总控户籍警动作，无 sessions 行）。
	if _, _, err := s.RegisterRole(projectID, col05, "executor_B", "b-1", tsOffset(0)); err != nil {
		t.Fatalf("预登记夹具失败: %v", err)
	}

	cases := []struct {
		name   string
		col    int64
		role   string
		expect bool
	}{
		{"registry 命中（预登记）", col05, "executor_B", true},
		{"sessions 存量命中（零打断）", col05, "executor_A", true},
		{"双轨皆无（错名新格）", col05, "executor-A", false},
		{"同栏未登记异 role", col05, "executor_C", false},
		{"异栏同 role 不外溢", col06, "executor_B", false},
		{"controller 不受本表约束面外的误判", col05, "controller", false},
	}
	for _, tc := range cases {
		got, err := s.RoleKnown(projectID, tc.col, tc.role)
		if err != nil {
			t.Fatalf("%s: RoleKnown 失败: %v", tc.name, err)
		}
		if got != tc.expect {
			t.Errorf("%s: RoleKnown = %v，期望 %v", tc.name, got, tc.expect)
		}
	}
}

// TestListKnownRolesUnion 格清单并集：registry 与 sessions 的 role 去重并集
// （声明端教学清单+投递端候选兜底共用源）；空域=空清单零行。
func TestListKnownRolesUnion(t *testing.T) {
	s := openTemp(t)
	projectID, col05, col06 := roleRegFixture(t, s)

	for _, r := range []string{"executor_A", "executor_B"} {
		if _, err := s.UpsertSession(projectID, col05, "sess-"+r, r); err != nil {
			t.Fatalf("存量夹具 %s 失败: %v", r, err)
		}
	}
	if _, _, err := s.RegisterRole(projectID, col05, "executor_B", "dup", tsOffset(0)); err != nil {
		t.Fatalf("预登记夹具（与存量同 role 交叉）失败: %v", err)
	}
	if _, _, err := s.RegisterRole(projectID, col05, "controller", "", tsOffset(0)); err != nil {
		t.Fatalf("预登记夹具 controller 失败: %v", err)
	}

	roles, err := s.ListKnownRoles(projectID, col05)
	if err != nil {
		t.Fatalf("清单查询失败: %v", err)
	}
	want := []string{"controller", "executor_A", "executor_B"} // 去重升序（B 与 A 交叉去重）
	if len(roles) != len(want) {
		t.Fatalf("清单 = %v，期望 %v（恰 %d 格）", roles, want, len(want))
	}
	for i := range want {
		if roles[i] != want[i] {
			t.Errorf("清单[%d] = %q，期望 %q（升序）", i, roles[i], want[i])
		}
	}

	if empty, err := s.ListKnownRoles(projectID, col06); err != nil || len(empty) != 0 {
		t.Errorf("空域清单 = %v (err=%v)，期望空", empty, err)
	}
}

// TestRoleKnownEmptyRole 登记与判存对空白 role 的本地防线：空/纯空白 role 登记
// 拒（ErrRoleInvalid——handler TrimSpace 前置，store 兜底同防线）；RoleKnown 空串
// 返回 false 零查库（错名空串快速短路，不发无谓读往返）。
func TestRoleKnownEmptyRole(t *testing.T) {
	s := openTemp(t)
	projectID, col05, _ := roleRegFixture(t, s)

	if _, _, err := s.RegisterRole(projectID, col05, "  ", "", tsOffset(0)); !errors.Is(err, ErrRoleInvalid) {
		t.Errorf("空白 role 登记 err = %v，期望 ErrRoleInvalid", err)
	}
	if got, err := s.RoleKnown(projectID, col05, ""); err != nil || got {
		t.Errorf("空串 RoleKnown = (%v, %v)，期望 (false, nil)", got, err)
	}
}

// ---- M-58 会话行预注册制（task-session-register T1/T2/T3 判定源三函数）----

// TestWindowKnown M-58 窗名白名单判存：registry.session（同坐标非空 session 列）
// ∪ sessions.name（同坐标存量历史行）双轨任一命中=放行；空 session 快速 false；
// 空值行（role 格登记不带 --session）不参与窗名白名单（候裁 d 定案）。
func TestWindowKnown(t *testing.T) {
	s := openTemp(t)
	projectID, col05, col06 := roleRegFixture(t, s)

	// registry 面：窗名绑定登记（role 格+窗名）。
	if _, _, err := s.RegisterRole(projectID, col05, "executor_B", "executor-b-1", tsOffset(0)); err != nil {
		t.Fatalf("登记窗名行失败: %v", err)
	}
	// registry 面：role 格登记（session 空——不参与窗名白名单）。
	if _, _, err := s.RegisterRole(projectID, col05, "executor", "", tsOffset(0)); err != nil {
		t.Fatalf("role 格登记失败: %v", err)
	}
	// sessions 面：存量历史行（含死行）。
	t0 := tsOffset(0)
	if _, err := s.DB.Exec(`INSERT INTO sessions (project_id, column_id, name, role, last_seen_at, created_at)
		VALUES (?, ?, 'controller-A', 'controller', ?, ?)`, projectID, col05, t0, t0); err != nil {
		t.Fatalf("插存量行失败: %v", err)
	}

	// 命中两态。
	for _, tc := range []struct {
		what, session string
		want          bool
	}{
		{"registry 窗名命中", "executor-b-1", true},
		{"sessions 存量命中", "controller-A", true},
		{"空值 role 格行不进白名单", "executor", false},
		{"未登记窗名", "ghost-window", false},
		{"空 session 快速 false", "", false},
	} {
		got, err := s.WindowKnown(projectID, col05, tc.session)
		if err != nil {
			t.Fatalf("%s 判存失败: %v", tc.what, err)
		}
		if got != tc.want {
			t.Errorf("%s（%q）= %v，期望 %v", tc.what, tc.session, got, tc.want)
		}
	}
	// 异栏隔离：同窗名在 06 栏未登记。
	if got, _ := s.WindowKnown(projectID, col06, "executor-b-1"); got {
		t.Error("异栏同窗名 = true，期望 false（白名单同 project+column 坐标隔离）")
	}
}

// TestRegisteredWindowOf M-58 一格一人闸判定源：返回同坐标同 role 已绑窗名
// （registry.session 非空行）；未绑=false；同 role 二窗名登记拒绝面由登记端依此裁决。
func TestRegisteredWindowOf(t *testing.T) {
	s := openTemp(t)
	projectID, col05, col06 := roleRegFixture(t, s)

	if _, _, err := s.RegisterRole(projectID, col05, "executor_B", "executor-b-1", tsOffset(0)); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	// role 格登记（空 session）不覆盖已绑窗名查询。
	if _, _, err := s.RegisterRole(projectID, col05, "executor", "", tsOffset(0)); err != nil {
		t.Fatalf("role 格登记失败: %v", err)
	}

	got, has, err := s.RegisteredWindowOf(projectID, col05, "executor_B")
	if err != nil || !has || got != "executor-b-1" {
		t.Errorf("RegisteredWindowOf = (%q,%v,%v)，期望 (executor-b-1,true,nil)", got, has, err)
	}
	if _, has, _ := s.RegisteredWindowOf(projectID, col05, "executor"); has {
		t.Error("role 格（session 空）has = true，期望 false（空值行非窗名绑定）")
	}
	if _, has, _ := s.RegisteredWindowOf(projectID, col06, "executor_B"); has {
		t.Error("异栏 has = true，期望 false（坐标隔离）")
	}
}

// TestColumnHasAnyIdentity M-58 空栏缝判定源：registry∪sessions 任一行=非空栏
// （controller 声明照判存）；双空=空栏（controller bootstrap 缝放行）。
func TestColumnHasAnyIdentity(t *testing.T) {
	s := openTemp(t)
	projectID, col05, col06 := roleRegFixture(t, s)

	if got, _ := s.ColumnHasAnyIdentity(projectID, col06); got {
		t.Error("空栏（registry∪sessions 双空）= true，期望 false（空栏缝放行态）")
	}
	if _, _, err := s.RegisterRole(projectID, col05, "executor_B", "", tsOffset(0)); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if got, _ := s.ColumnHasAnyIdentity(projectID, col05); !got {
		t.Error("registry 有行后 = false，期望 true（非空栏照判存）")
	}
}

// TestRegisterRoleWindowBind M-58 幂等补绑（task-session-register T2 联动）：
// role 格先登记（session 空）后 --session 补绑=「格先登记、窗后绑定」两步走动线
// （空→非空信息增量放行，created 仍 false）；非空→非空换绑仍零写保留首登值
// （一格一人闸上游在 handler 层先拒，store 层守恒防御）。
func TestRegisterRoleWindowBind(t *testing.T) {
	s := openTemp(t)
	projectID, col05, _ := roleRegFixture(t, s)

	// role 格先登记（session 空）。
	if _, created, err := s.RegisterRole(projectID, col05, "executor_B", "", tsOffset(0)); err != nil || !created {
		t.Fatalf("role 格登记 = (created=%v, err=%v)，期望 created=true 无错", created, err)
	}
	// 补绑：空→非空放行（updated 行回显新窗名）。
	got, created, err := s.RegisterRole(projectID, col05, "executor_B", "executor-b-1", tsOffset(5))
	if err != nil {
		t.Fatalf("补绑失败: %v", err)
	}
	if created {
		t.Error("补绑 created = true，期望 false（幂等键命中，非新插）")
	}
	if got.Session != "executor-b-1" {
		t.Errorf("补绑后 session = %q，期望 executor-b-1", got.Session)
	}
	// 窗名白名单随即命中（补绑生效可观测面）。
	if ok, _ := s.WindowKnown(projectID, col05, "executor-b-1"); !ok {
		t.Error("补绑后 WindowKnown(executor-b-1) = false，期望 true")
	}
	// 非空→非空：仍零写保留首登值（守恒防御）。
	got2, _, err := s.RegisterRole(projectID, col05, "executor_B", "other-window", tsOffset(10))
	if err != nil {
		t.Fatalf("换绑尝试失败: %v", err)
	}
	if got2.Session != "executor-b-1" {
		t.Errorf("非空→非空 session = %q，期望保留首登 executor-b-1（零写）", got2.Session)
	}
}

// TestRegisterRoleUnbind 撤绑（M-58 审查 P2-1，Phase B T7）：已绑窗名格以
// register --session ""（空值）清空放行——「撤旧绑新」换名动线的命令面（现状
// 幂等零写静默 no-op=TDD 红态）。清空后格仍在（格≠窗——RoleKnown 照判存），
// registered 窗名可重绑（空→非空补绑分支复用）。
func TestRegisterRoleUnbind(t *testing.T) {
	s := openTemp(t)
	projectID, col05, _ := roleRegFixture(t, s)

	// 首绑窗名。
	if _, created, err := s.RegisterRole(projectID, col05, "executor_B", "win-a", tsOffset(0)); err != nil || !created {
		t.Fatalf("首绑失败: created=%v err=%v", created, err)
	}
	// 撤绑：空 session 清空放行。
	entry, created, err := s.RegisterRole(projectID, col05, "executor_B", "", tsOffset(5))
	if err != nil {
		t.Fatalf("撤绑失败: %v", err)
	}
	if created {
		t.Errorf("撤绑 created=%v，期望幂等更新 false", created)
	}
	if entry.Session != "" {
		t.Errorf("撤绑后 session=%q，期望空（已清空）", entry.Session)
	}
	// 撤绑后重绑新窗名（空→非空补绑分支复用=换名动线全程走通）。
	entry, created, err = s.RegisterRole(projectID, col05, "executor_B", "win-b", tsOffset(10))
	if err != nil || created {
		t.Fatalf("重绑新窗失败: created=%v err=%v", created, err)
	}
	if entry.Session != "win-b" {
		t.Errorf("重绑 session=%q，期望 win-b", entry.Session)
	}
}

// TestRegisterRoleUnbindKeepsBindings 撤绑×绑定表交互口径（预审 P2-6 定案）：
// 撤绑不动 session_bindings（绑定表独立权威）——撤窗名登记后绑定解析照命中，
// 文案提示「旧窗请关窗或显式重声明」（handler 面）。
func TestRegisterRoleUnbindKeepsBindings(t *testing.T) {
	s := openTemp(t)
	const hostID = "sess_11111111-2222-4333-8444-555555555555"
	if _, err := s.UpsertBinding(SessionBinding{
		HostSessionID: hostID,
		Project:       "p", Column: "05", Session: "win-a", Role: "executor", RuntimeScope: "main",
	}, tsOffset(0)); err != nil {
		t.Fatalf("预绑失败: %v", err)
	}
	projectID, col05, _ := roleRegFixture(t, s)
	if _, _, err := s.RegisterRole(projectID, col05, "executor_B", "win-a", tsOffset(1)); err != nil {
		t.Fatalf("首绑失败: %v", err)
	}
	if _, _, err := s.RegisterRole(projectID, col05, "executor_B", "", tsOffset(5)); err != nil {
		t.Fatalf("撤绑失败: %v", err)
	}
	// 绑定表不受撤绑影响。
	if _, ok, _ := s.GetBinding(hostID); !ok {
		t.Error("撤绑竟影响绑定表，期望不动（P2-6 定案：绑定表独立）")
	}
}
