package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// session_bindings 宿主会话绑定表访问层（M-60 Phase A，task-m60-bindings T1）：
// 主轴=「服务端绑定表+全通道自动加载」——调用面自动携带窗凭据（host session
// id）→本表解析→身份自动加载，AI 零记忆零传参；四参从「调用参数」降格为
// 「一次性声明+服务端登记」。表 DDL 单源在迁移 v7（store.go，IF NOT EXISTS 幂等，
// 不入 schema.sql——v4/v5/v6 惯例：发布后整表增补不入 v1 冻结基线，存量库永不
// 重跑 v1）。存 project/column 为 code 文本非 id 外键：绑定解析在 serve 中间件
// 回填四头后由既有心跳链（项目/栏目存在性校验）把关，与声明面同一防线，本表
// 不重复硬校验。

// hostIDLen 合法主会话 id 总长：`sess_`（5）+ uuid（36）=41（4.2.1 实测形态，
// 探证纪要 §六 P1-2）。
const hostIDLen = 41

// ErrBindingIDInvalid 写入权双闸拒绝（形态/scope 不合——仅拒落表，不拒请求级
// 解析；教学句随 wrap 消息携带具体形态缺陷）。
var ErrBindingIDInvalid = errors.New("host_session_id 形态不合法")

// SessionBinding session_bindings 行（绑定登记/解析返回）。
type SessionBinding struct {
	HostSessionID string `json:"host_session_id"`
	Project       string `json:"project"`
	Column        string `json:"column"`
	Session       string `json:"session"`
	Role          string `json:"role"`
	RuntimeScope  string `json:"runtime_scope"`
	BoundAt       string `json:"bound_at"`
	LastUsedAt    string `json:"last_used_at"`
}

// ValidateHostSessionID 双闸①：宿主会话 id 形态校验（独立形态判定源——T1 写入
// 面/T5 CLI env 本地校验/T3 MCP 双闸复用）。合法=`sess_<uuid>` 41 位主会话形态；
// 拒：空白 / 含 `${`（直配形态漏字面量防护，审查 A1）/ `sess_subagent` 前缀
// （子代理 id 拒落表仅请求级解析——P1-2 判别依据）/ 非 sess_ 前缀 / 非 41 位。
func ValidateHostSessionID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: 空白", ErrBindingIDInvalid)
	}
	if strings.Contains(id, "${") {
		return fmt.Errorf("%w: 含 ${ 字面量（直配形态占位符漏展开防护）——请改配进程 env ZCODE_SESSION_ID 真值", ErrBindingIDInvalid)
	}
	if strings.HasPrefix(id, "sess_subagent") {
		return fmt.Errorf("%w: 子代理会话 id（sess_subagent 前缀）拒落表——子代理请显式传身份四参", ErrBindingIDInvalid)
	}
	if !strings.HasPrefix(id, "sess_") {
		return fmt.Errorf("%w: 非 sess_ 前缀", ErrBindingIDInvalid)
	}
	if len(id) != hostIDLen {
		return fmt.Errorf("%w: 长度 %d ≠ 主会话形态 %d 位（sess_<uuid>）", ErrBindingIDInvalid, len(id), hostIDLen)
	}
	return nil
}

// UpsertBinding 绑定登记（幂等 upsert+last_used_at 刷新；写入权双闸）：同
// host_session_id 重绑→行覆盖四元组+时间戳刷新（最近绑定 wins，方案 §2.4——
// 「回显不对即显式传纠正=重绑自愈」的存储面），created=false；首绑 created=true。
// 双闸拒（id 形态/scope≠main）→ErrBindingIDInvalid 且零落表。
func (s *Store) UpsertBinding(b SessionBinding, now string) (bool, error) {
	if err := ValidateHostSessionID(b.HostSessionID); err != nil {
		return false, err
	}
	if strings.TrimSpace(b.RuntimeScope) != "main" {
		return false, fmt.Errorf("%w: runtime_scope=%q ≠ main（写入权双闸②，审查 P1-2）", ErrBindingIDInvalid, b.RuntimeScope)
	}

	// 幂等前置查（created 判定：INSERT ON CONFLICT 的 changes 无法区分插/改）。
	var exists int
	err := s.DB.QueryRow(
		`SELECT 1 FROM session_bindings WHERE host_session_id = ?`, b.HostSessionID,
	).Scan(&exists)
	hasRow := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("store: 绑定幂等查询失败: %w", err)
	}

	_, err = s.DB.Exec(
		`INSERT INTO session_bindings
		   (host_session_id, project, column, session, role, runtime_scope, bound_at, last_used_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(host_session_id) DO UPDATE SET
		   project = excluded.project,
		   column  = excluded.column,
		   session = excluded.session,
		   role    = excluded.role,
		   bound_at = excluded.bound_at,
		   last_used_at = excluded.last_used_at`,
		b.HostSessionID, b.Project, b.Column, b.Session, b.Role, "main", now, now,
	)
	if err != nil {
		return false, fmt.Errorf("store: 绑定登记失败: %w", err)
	}
	return !hasRow, nil
}

// GetBinding 绑定解析：命中=（行,true,nil）；无绑定=（零值,false,nil）——serve 层
// 404 binding_not_found 判定源。形态不合法 id 恒未命中（表里只有双闸放行的合法
// id：「仅请求级解析尝试，拒绝落表」语义，方案 §2.3）。last_used_at 不在读路径
// 刷新（零读写放大；刷新只在 UpsertBinding 绑定/重绑时发生）。

// bindingPruneAgeDays 绑定清理阈值（task-cleanup-s6s7 T1 定案=30 天，可调常量）：
// last_used_at 早于 now-30d 的行视为死窗残留（重开窗=新 id 重声明即重绑自愈，
// 旧行无复活路径——清理零语义损失）。
const bindingPruneAgeDays = 30

// PruneBindings 绑定表清理（调用点=serve 启动迁移后顺手）：删 last_used_at <
// now-bindingPruneAgeDays 行，返回删除行数。只删 session_bindings（messages/
// ack_positions/registry 零触碰红线）；文本时间比较（RFC3339 同构单调——库内
// created_at/last_used_at 惯例同源）；空表安全零删除。
func (s *Store) PruneBindings(now string) (int64, error) {
	cutoff, err := time.Parse(time.RFC3339, now)
	if err != nil {
		return 0, fmt.Errorf("store: 清理基准时间解析失败: %w", err)
	}
	cutoff = cutoff.AddDate(0, 0, -bindingPruneAgeDays)
	res, err := s.DB.Exec(
		`DELETE FROM session_bindings WHERE last_used_at < ?`,
		cutoff.Format(time.RFC3339),
	)
	if err != nil {
		return 0, fmt.Errorf("store: 绑定表清理失败: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
func (s *Store) GetBinding(hostSessionID string) (SessionBinding, bool, error) {
	hostSessionID = strings.TrimSpace(hostSessionID)
	if hostSessionID == "" {
		return SessionBinding{}, false, nil
	}
	var b SessionBinding
	err := s.DB.QueryRow(
		`SELECT host_session_id, project, column, session, role, runtime_scope, bound_at, last_used_at
		 FROM session_bindings WHERE host_session_id = ?`, hostSessionID,
	).Scan(&b.HostSessionID, &b.Project, &b.Column, &b.Session, &b.Role, &b.RuntimeScope, &b.BoundAt, &b.LastUsedAt)
	if err == nil {
		return b, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SessionBinding{}, false, fmt.Errorf("store: 绑定解析查询失败: %w", err)
	}
	return SessionBinding{}, false, nil
}
