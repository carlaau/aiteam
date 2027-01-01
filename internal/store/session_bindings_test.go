package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// M-60 Phase A（task-m60-bindings T1）：session_bindings 宿主会话绑定表 CRUD 与
// 写入权双闸。主轴=「服务端绑定表+全通道自动加载」——调用面自动携带窗凭据
// （host session id）→serve 绑定表解析→身份自动加载，AI 零记忆零传参；四参从
// 「调用参数」降格为「一次性声明+服务端登记」。写入权双闸（方案 §2.3，审查
// P1-2 内解）：①id 形态（sess_<uuid> 41 位主会话形态；含 ${ 字面量拒——直配
// 形态漏字面量防护；sess_subagent 前缀拒落表仅请求级解析）②runtime_scope=main。
// 解析序=最近绑定 wins（PK 唯一一行，重绑覆盖=自愈闭环）。迁移 v7 落表
// （IF NOT EXISTS 幂等，不入 schema.sql——v4/v5/v6 惯例：发布后整表增补改 v1
// 冻结基线只会让存量库（永不重跑 v1）缺表）。

// validHostID 合法主会话 id（sess_<uuid> 41 位形态）。
const validHostID = "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e"

// TestUpsertBindingFirstAndRebind 首绑与重绑：首绑 created=true 落行；同 id 重绑
// 换四元组→行覆盖（最近绑定 wins，方案 §2.4）+bound_at/last_used_at 刷新+
// created=false——「接替=新窗贴同身份顶岗」与「回显不对显式传纠正=重绑自愈」
// 的存储面。GetBinding 命中返回覆盖后真身。
func TestUpsertBindingFirstAndRebind(t *testing.T) {
	s := openTemp(t)

	b1 := SessionBinding{
		HostSessionID: validHostID,
		Project:       "aiteam",
		Column:        "05",
		Session:       "executor_B",
		Role:          "executor",
		RuntimeScope:  "main",
	}
	created, err := s.UpsertBinding(b1, tsOffset(0))
	if err != nil {
		t.Fatalf("首绑失败: %v", err)
	}
	if !created {
		t.Fatalf("首绑 created=%v，期望 true", created)
	}

	// 重绑：同窗 id 换身份（纠正自愈闭环面）。
	b2 := b1
	b2.Project, b2.Column, b2.Session, b2.Role = "aiteam", "05", "controller-A", "controller"
	created, err = s.UpsertBinding(b2, tsOffset(5))
	if err != nil {
		t.Fatalf("重绑失败: %v", err)
	}
	if created {
		t.Errorf("重绑 created=%v，期望幂等覆盖 false", created)
	}

	got, ok, err := s.GetBinding(validHostID)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !ok {
		t.Fatalf("解析未命中，期望重绑后真身")
	}
	if got.Session != "controller-A" || got.Role != "controller" {
		t.Errorf("解析行 = %+v，期望重绑覆盖后的新四元组（最近绑定 wins）", got)
	}
	if got.BoundAt != tsOffset(5) || got.LastUsedAt != tsOffset(5) {
		t.Errorf("时间戳 = bound_at=%q last_used_at=%q，期望重绑刷新为 %q", got.BoundAt, got.LastUsedAt, tsOffset(5))
	}
	if got.RuntimeScope != "main" {
		t.Errorf("runtime_scope=%q，期望缺省 main", got.RuntimeScope)
	}
}

// TestBindingIDDoubleGate 写入权双闸四拒形态+scope 拒：空白 / 非 sess_<uuid> 41 位
// 形态 / 含 ${ 字面量（直配形态漏字面量防护，审查 A1）/ sess_subagent 前缀（子
// 代理 id 拒落表仅请求级解析）/ runtime_scope≠main——全部 ErrBindingIDInvalid
// 且零落表（GetBinding 未命中=拒绝写不产生半态）。
func TestBindingIDDoubleGate(t *testing.T) {
	s := openTemp(t)

	cases := []struct {
		name string
		id   string
	}{
		{"空白", "   "},
		{"非 sess 前缀", "abc_8e806c81-6ba3-4c23-95e2-46000971dd2e"},
		{"长度不符", "sess_short"},
		{"${ 字面量", "${ZCODE_SESSION_ID}"},
		{"subagent 前缀", strings.Repeat("sess_subagent", 2)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.UpsertBinding(SessionBinding{
				HostSessionID: tc.id,
				Project:       "aiteam", Column: "05",
				Session: "executor_B", Role: "executor", RuntimeScope: "main",
			}, tsOffset(0))
			if !errors.Is(err, ErrBindingIDInvalid) {
				t.Fatalf("形态 %q 拒绝: err=%v，期望 ErrBindingIDInvalid", tc.id, err)
			}
			if _, ok, _ := s.GetBinding(tc.id); ok {
				t.Errorf("形态 %q 拒绝后竟命中绑定行，期望零落表", tc.id)
			}
		})
	}

	// 双闸②：runtime_scope≠main 拒落表（id 形态合法仍拒——scope 判别依据，审查 P1-2）。
	_, err := s.UpsertBinding(SessionBinding{
		HostSessionID: validHostID,
		Project:       "aiteam", Column: "05",
		Session: "executor_B", Role: "executor", RuntimeScope: "subagent",
	}, tsOffset(0))
	if !errors.Is(err, ErrBindingIDInvalid) {
		t.Fatalf("scope=subagent 拒绝: err=%v，期望 ErrBindingIDInvalid", err)
	}
	if _, ok, _ := s.GetBinding(validHostID); ok {
		t.Errorf("scope 拒后竟命中绑定行，期望零落表")
	}
}

// TestGetBindingStates 解析失败态区分：合法 id 未绑定=（零值,false,nil）无绑定态
// （serve 层 404 binding_not_found 判定源）；形态不合法 id 解析恒未命中（表里只有
// 合法 id——「仅请求级解析尝试，拒绝落表」语义）；ValidateHostSessionID 独立
// 形态判定源（T5 CLI env 本地退 2/T3 MCP 双闸复用，不发读往返）。
func TestGetBindingStates(t *testing.T) {
	s := openTemp(t)

	// 合法 id 未绑定：无绑定态。
	if _, ok, err := s.GetBinding(validHostID); ok || err != nil {
		t.Fatalf("未绑定解析 = (ok=%v, err=%v)，期望 (false, nil)", ok, err)
	}
	// 形态不合法 id 解析：恒未命中（零读往返也无妨，语义=无绑定）。
	if _, ok, err := s.GetBinding("${ZCODE_SESSION_ID}"); ok || err != nil {
		t.Fatalf("形态不合法解析 = (ok=%v, err=%v)，期望 (false, nil)", ok, err)
	}
	// 独立形态判定源：合法过/四拒形态各拒。
	if err := ValidateHostSessionID(validHostID); err != nil {
		t.Errorf("合法 id 校验误拒: %v", err)
	}
	for _, bad := range []string{"", "${X}", "sess_subagent_0123456789abcdef0123456789abcdef0123456789", "nope"} {
		if err := ValidateHostSessionID(bad); !errors.Is(err, ErrBindingIDInvalid) {
			t.Errorf("形态 %q 校验: err=%v，期望 ErrBindingIDInvalid", bad, err)
		}
	}
}

// TestSchemaUpgradeV6ToV7 存量库升级（任务书 T7 幕〇必测的 store 层面）：停在
// user_version=6 的存量库（v0.5.2 现役）重开→迁移 v7 自动补 session_bindings 表
// +user_version=7——append-only 迁移链对存量库零重跑、增量幂等补表。
// 构造法：Open 跑至最新后降版（user_version=6+DROP v7 表）→Close→重开。
func TestSchemaUpgradeV6ToV7(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aiteam.db")

	// 第一开：至最新版，随后人为降回 v6 现役态（DROP v7 表+写 user_version=6）。
	// v0.6-M63 起 sentinels 表也须降回 v7 形态（DROP 后按 v1 基线重建——additive
	// 列迁移 v8 的 ALTER 不可对已含新列的表重复执行；sentinels 数据为测试夹具，
	// 重建后由第二开的迁移链自然补齐身份两列）。
	s1, err := Open(path)
	if err != nil {
		t.Fatalf("首开失败: %v", err)
	}
	if _, err := s1.DB.Exec(`DROP TABLE session_bindings`); err != nil {
		t.Fatalf("DROP v7 表失败: %v", err)
	}
	if _, err := s1.DB.Exec(`DROP TABLE sentinels`); err != nil {
		t.Fatalf("DROP sentinels 失败: %v", err)
	}
	if _, err := s1.DB.Exec(`CREATE TABLE sentinels (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id   INTEGER NOT NULL REFERENCES sessions(id),
  project_id   INTEGER NOT NULL REFERENCES projects(id),
  column_id    INTEGER NOT NULL REFERENCES columns(id),
  role         TEXT    NOT NULL,
  started_at   TEXT    NOT NULL,
  last_ping_at TEXT    NOT NULL,
  UNIQUE (session_id, column_id, role)
)`); err != nil {
		t.Fatalf("按 v1 基线重建 sentinels 失败: %v", err)
	}
	if _, err := s1.DB.Exec(`PRAGMA user_version=6`); err != nil {
		t.Fatalf("降版失败: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}

	// 第二开：存量库升级面——v7 自动补表。
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("存量库重开失败: %v", err)
	}
	defer func() { _ = s2.Close() }()
	var uv int
	if err := s2.DB.QueryRow(`PRAGMA user_version`).Scan(&uv); err != nil {
		t.Fatalf("读 user_version 失败: %v", err)
	}
	if uv != len(migrations) {
		t.Fatalf("重开后 user_version=%d，期望 %d（迁移 v7 已应用）", uv, len(migrations))
	}
	// 补表在位且可写（双闸面走通=表结构正确）。
	if _, err := s2.UpsertBinding(SessionBinding{
		HostSessionID: validHostID,
		Project:       "aiteam", Column: "05",
		Session: "executor_B", Role: "executor", RuntimeScope: "main",
	}, tsOffset(0)); err != nil {
		t.Fatalf("升级后绑定写入失败: %v", err)
	}
	if _, ok, _ := s2.GetBinding(validHostID); !ok {
		t.Fatalf("升级后绑定解析未命中，期望表可用")
	}
}

// TestPruneBindings 绑定表清理策略（Phase C 前搭车批，task-cleanup-s6s7 T1——
// 30 天定案落地）：last_used_at < now-30d 行删；30 天内保留；边界值（恰 30 天
// 整）保留（< 严格小于）；空表安全零错；只删 session_bindings 零触碰他表。
func TestPruneBindings(t *testing.T) {
	s := openTemp(t)
	now := "2026-12-18T00:00:00Z"
	day := func(n int) string {
		t := time.Time{}
		_ = t
		// 从 now 回退 n 天（RFC3339 文本运算——测试面用 time.Parse 稳妥）。
		base, _ := time.Parse(time.RFC3339, now)
		return base.AddDate(0, 0, -n).Format(time.RFC3339)
	}
	mk := func(id string, used string) {
		if _, err := s.UpsertBinding(SessionBinding{
			HostSessionID: id,
			Project:       "p", Column: "05", Session: "s-" + id[:6], Role: "executor", RuntimeScope: "main",
		}, used); err != nil {
			t.Fatalf("预绑 %s 失败: %v", id, err)
		}
	}
	mk("sess_11111111-2222-4333-8444-555555555555", day(31)) // 超期→删
	mk("sess_22222222-2222-4333-8444-555555555555", day(30)) // 恰 30 天→保留（< 严格小于）
	mk("sess_33333333-2222-4333-8444-555555555555", day(29)) // 30 天内→保留
	mk("sess_44444444-2222-4333-8444-555555555555", day(0))  // 今天→保留

	deleted, err := s.PruneBindings(now)
	if err != nil {
		t.Fatalf("PruneBindings 失败: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("删除行数 = %d，期望 1（仅超期行）", deleted)
	}
	for _, tc := range []struct {
		id    string
		alive bool
	}{
		{"sess_11111111-2222-4333-8444-555555555555", false},
		{"sess_22222222-2222-4333-8444-555555555555", true},
		{"sess_33333333-2222-4333-8444-555555555555", true},
		{"sess_44444444-2222-4333-8444-555555555555", true},
	} {
		if _, ok, _ := s.GetBinding(tc.id); ok != tc.alive {
			t.Errorf("绑定 %s 存活=%v，期望 %v", tc.id, ok, tc.alive)
		}
	}
	// 空表安全：再跑一次零删除零错。
	deleted, err = s.PruneBindings(now)
	if err != nil || deleted != 0 {
		t.Errorf("二次清理 = (%d, %v)，期望 (0, nil)", deleted, err)
	}
}
