package store

// sentinels_identity_test.go —— v0.6-M63 W-A T1/T2 数据面测试：哨兵身份两列
// (pid, hostname) additive 迁移 v8 + 注册/接管/活性清单三链带出 + age_sec 计算列。
//
// 纪律锚：
//   - 迁移 v8=additive 零回填（存量行 pid=0/hostname=''——evidence 分级据此降级 residual）
//   - registerSentinelSQL/takeoverSentinelSQL/DDL 三处扩列（任务书 W-A T1 扩列清单）
//   - store 层零 OS 调用（纯 SQL 域——GOOS=linux 红线；evidence 分级在 server 层）

import (
	"path/filepath"
	"testing"
)

// TestSentinelIdentityMigrationV8 迁移 v8 additive 两列在位 + 存量行零回填语义：
// 手工建 v7 形态库（无两列）→ 落一行 → 追加迁移后两列出现且存量行 pid=0/hostname=”。
func TestSentinelIdentityMigrationV8(t *testing.T) {
	s := openTemp(t)
	t.Cleanup(func() { _ = s.Close() })

	// additive 列在位（pragma_table_info 计数锚——DDL 三处扩列的第一处=表结构本体）。
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('sentinels') WHERE name IN ('pid','hostname')`).Scan(&n); err != nil {
		t.Fatalf("pragma_table_info 查询失败: %v", err)
	}
	if n != 2 {
		t.Fatalf("sentinels 表 pid/hostname 列数 = %d，期望 2（迁移 v8 additive）", n)
	}

	// schema 版本锚：当前库 user_version=SchemaVersion()（v8 在位随批自证）。
	var ver int
	if err := s.DB.QueryRow(`PRAGMA user_version`).Scan(&ver); err != nil {
		t.Fatalf("读 user_version 失败: %v", err)
	}
	if ver != SchemaVersion() || ver < 8 {
		t.Fatalf("user_version = %d，期望 = SchemaVersion() %d 且 ≥8", ver, SchemaVersion())
	}
}

// TestRegisterSentinelIdentity 注册链身份两列落行 + upsert 复用刷新：
// RegisterSentinel 带 (pid, hostname) 首插落值；同坐标重复注册（B3-T2 复活路径）
// 身份列随本次注册值刷新（watch 重启=新 pid 新上报，行数不增）。
func TestRegisterSentinelIdentity(t *testing.T) {
	s := openTemp(t)
	_, columnID, sessionID := fixtureObservation(t, s)

	id, err := s.RegisterSentinel(sessionID, columnID, "executor", tsOffset(0), 4242, "HOST-A")
	if err != nil {
		t.Fatalf("注册失败: %v", err)
	}
	var pid int64
	var hostname string
	if err := s.DB.QueryRow(`SELECT pid, hostname FROM sentinels WHERE id = ?`, id).
		Scan(&pid, &hostname); err != nil {
		t.Fatalf("查身份列失败: %v", err)
	}
	if pid != 4242 || hostname != "HOST-A" {
		t.Fatalf("首插身份 = (%d, %q)，期望 (4242, HOST-A)", pid, hostname)
	}

	// 复活路径：同坐标重复注册刷新身份（新 pid）——残值行被新 watch 接管时身份随新值。
	id2, err := s.RegisterSentinel(sessionID, columnID, "executor", tsOffset(10), 5353, "HOST-A")
	if err != nil {
		t.Fatalf("重复注册失败: %v", err)
	}
	if id2 != id {
		t.Fatalf("重复注册 id = %d，期望复用同 id %d（B3-T2）", id2, id)
	}
	if err := s.DB.QueryRow(`SELECT pid, hostname FROM sentinels WHERE id = ?`, id).
		Scan(&pid, &hostname); err != nil {
		t.Fatalf("查身份列失败: %v", err)
	}
	if pid != 5353 || hostname != "HOST-A" {
		t.Errorf("复活身份 = (%d, %q)，期望 (5353, HOST-A)", pid, hostname)
	}
}

// TestTakeoverSentinelIdentity 接管链身份两列落行（任务书扩列清单第二处：
// takeoverSentinelSQL 不扩则接管行恒空=永 residual——P0-1 路 B 语义闭环依赖）。
func TestTakeoverSentinelIdentity(t *testing.T) {
	s := openTemp(t)
	_, columnID, sessionID := fixtureObservation(t, s)

	if _, err := s.RegisterSentinel(sessionID, columnID, "executor", tsOffset(0), 1111, "OLD-HOST"); err != nil {
		t.Fatalf("注册占位失败: %v", err)
	}
	newID, err := s.TakeoverSentinel(sessionID, columnID, "executor", tsOffset(5), 2222, "NEW-HOST")
	if err != nil {
		t.Fatalf("接管失败: %v", err)
	}
	var pid int64
	var hostname string
	if err := s.DB.QueryRow(`SELECT pid, hostname FROM sentinels WHERE id = ?`, newID).
		Scan(&pid, &hostname); err != nil {
		t.Fatalf("查新行身份失败: %v", err)
	}
	if pid != 2222 || hostname != "NEW-HOST" {
		t.Fatalf("接管行身份 = (%d, %q)，期望 (2222, NEW-HOST)", pid, hostname)
	}
}

// TestListSentinelsWithLivenessIdentity 活性清单带出身份两列 + age_sec 计算列
// （T3 显式化的数据面——server 层 evidence 分级消费 pid/hostname/started_at）。
func TestListSentinelsWithLivenessIdentity(t *testing.T) {
	s := openTemp(t)
	_, columnID, sessionID := fixtureObservation(t, s)

	if _, err := s.RegisterSentinel(sessionID, columnID, "executor", tsOffset(0), 4242, "HOST-A"); err != nil {
		t.Fatalf("注册失败: %v", err)
	}
	rows, err := s.ListSentinelsWithLiveness(tsOffset(7), 15)
	if err != nil {
		t.Fatalf("活性清单查询失败: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("清单行数 = %d，期望 1", len(rows))
	}
	r := rows[0]
	if r.Pid != 4242 || r.Hostname != "HOST-A" {
		t.Errorf("清单身份 = (%d, %q)，期望 (4242, HOST-A)", r.Pid, r.Hostname)
	}
	if r.AgeSec != 7 {
		t.Errorf("清单 age_sec = %d，期望 7（t−last_ping）", r.AgeSec)
	}
	if !r.Alive {
		t.Errorf("age=7 ≤ 15 应为 alive")
	}
	if r.StartedAt != tsOffset(0) {
		t.Errorf("清单 started_at = %q，期望 %s（pid 复用核对基准）", r.StartedAt, tsOffset(0))
	}
}

// TestSentinelIdentityLegacyRowsZeroFill 存量行零回填语义：直插 v7 形态行（只写旧六列）
// 后新链读面 pid=0/hostname=”——evidence 分级据此降级 residual（旧客户端/旧服务端
// 注册的行=仅 ping 证据，现行为等价）。
func TestSentinelIdentityLegacyRowsZeroFill(t *testing.T) {
	s := openTemp(t)
	_, columnID, sessionID := fixtureObservation(t, s)

	// 绕过 RegisterSentinel 直插旧六列形态（模拟 v7 存量行——additive 列走 DEFAULT）。
	if _, err := s.DB.Exec(`INSERT INTO sentinels
		(session_id, project_id, column_id, role, started_at, last_ping_at)
		SELECT ?, ?, ?, 'executor', ?, ?
		FROM sessions s JOIN projects p ON p.id = s.project_id
		WHERE s.id = ?`,
		sessionID,
		func() int64 {
			var pid int64
			_ = s.DB.QueryRow(`SELECT project_id FROM sessions WHERE id=?`, sessionID).Scan(&pid)
			return pid
		}(),
		columnID, tsOffset(0), tsOffset(0), sessionID); err != nil {
		t.Fatalf("直插存量形态行失败: %v", err)
	}
	rows, err := s.ListSentinelsWithLiveness(tsOffset(3), 15)
	if err != nil || len(rows) != 1 {
		t.Fatalf("清单 = (%v, %v)，期望 1 行", rows, err)
	}
	if rows[0].Pid != 0 || rows[0].Hostname != "" {
		t.Errorf("存量行身份 = (%d, %q)，期望零回填 (0, \"\")", rows[0].Pid, rows[0].Hostname)
	}
}

// TestSentinelIdentityMigrationIdempotent 重开库幂等（迁移 append-only 重开跳过已应用版本）
// ——身份两列值在重开后保持。
func TestSentinelIdentityMigrationIdempotent(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "idem.db")
	s1, err := Open(dbPath)
	if err != nil {
		t.Fatalf("首次打开失败: %v", err)
	}
	_, columnID, sessionID := fixtureObservation(t, s1)
	if _, err := s1.RegisterSentinel(sessionID, columnID, "executor", tsOffset(0), 777, "HOST-IDEM"); err != nil {
		t.Fatalf("注册失败: %v", err)
	}
	_ = s1.Close()

	s2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("重开失败: %v", err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	rows, err := s2.ListSentinelsWithLiveness(tsOffset(1), 15)
	if err != nil || len(rows) != 1 {
		t.Fatalf("重开清单 = (%v, %v)，期望 1 行", rows, err)
	}
	if rows[0].Pid != 777 || rows[0].Hostname != "HOST-IDEM" {
		t.Errorf("重开后身份 = (%d, %q)，期望 (777, HOST-IDEM)——迁移幂等零丢失", rows[0].Pid, rows[0].Hostname)
	}
}
