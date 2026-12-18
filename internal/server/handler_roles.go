package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"aiteam/internal/store"
	"aiteam/internal/types"
)

// role register/list 端点（M-55，task-target-register T1）：格=预登记资源
// （户口本，总控=户籍警）——登记合法 (项目,栏目,role) 格清单，role list 观测。
// 对称 column register 惯例（POST 201/审计留痕/域解析 404 两态），幂等语义对称
// 哨兵 register（同键 200 零写返回既有行）。自举豁免=heartbeatExemptSystemActions
// 表 POST /api/v1/roles（对称 projects 先例：登记命令自身无身份可带——空库死结
// 第三层豁免面）。

// handleRoleRegister POST /api/v1/roles：登记合法格。请求体 {project,column,
// role[,session]}；role 形态闸=中间件①′同款三形态（controller/executor/
// executor_<标识>），400 invalid_role；域解析 404 project_not_found/column_not_found；
// 成功 201 {id,role,session,created_at}，幂等重放 200 同形状（created_at/session
// 保留首登值——零写语义）。审计 role.register（登记类动作全留痕 AC2.4 惯例）。
func (s *Server) handleRoleRegister(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Project string `json:"project"`
		Column  string `json:"column"`
		Role    string `json:"role"`
		Session string `json:"session"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	projCode := strings.TrimSpace(req.Project)
	colCode := strings.TrimSpace(req.Column)
	role := strings.TrimSpace(req.Role)

	// role 形态闸（中间件①′同款三形态——登记面与声明面同一规约，防登记过形态
	// 外 role 使声明面双轨判定被登记面绕开）。
	if role != "controller" && role != "executor" && !strings.HasPrefix(role, "executor_") {
		types.WriteError(w, http.StatusBadRequest, types.CodeInvalidRole,
			"invalid_role: "+role+"（合法：controller / executor / executor_<标识>）")
		return
	}

	ref, err := s.st.GetProjectColumnForSession(projCode, colCode)
	if err != nil {
		s.writeStoreError(w, err) // ErrProjectNotFound/ErrColumnNotFound→404 两态
		return
	}

	// 一格一人闸（M-58，task-session-register T2）：同 role 已绑窗名（registry
	// .session 非空行）时再登记第二窗名 → 409 session_window_taken+一格一人教学句
	// +现有窗名提示。同窗名重放不拦（继续走 RegisterRole 幂等前置查=200 already_
	// registered）；role 格预登记（session 空）不受闸——格登记与窗名绑定分离。
	sessName := strings.TrimSpace(req.Session)
	if sessName != "" {
		boundWin, bound, err := s.st.RegisteredWindowOf(ref.ProjectID, ref.ColumnID, role)
		if err != nil {
			slog.Error("已绑窗名查询失败", "err", err)
			types.WriteError(w, http.StatusInternalServerError, types.CodeInternalError, "已绑窗名查询失败")
			return
		}
		if bound && boundWin != sessName {
			types.WriteError(w, http.StatusConflict, types.CodeSessionWindowTaken,
				fmt.Sprintf("role %q 在栏目 %s 已登记窗名 %q（一格一人：同 role 至多一窗名，换名=先撤旧窗名登记再绑新名）——第二窗名 %q 拒绝",
					role, colCode, boundWin, sessName))
			return
		}
	}

	entry, created, err := s.st.RegisterRole(ref.ProjectID, ref.ColumnID, role, req.Session, types.NowUTC())
	if err != nil {
		slog.Error("role 登记失败", "err", err)
		types.WriteError(w, http.StatusInternalServerError, types.CodeInternalError, "role 登记失败")
		return
	}
	if created {
		// 审计留痕（AC2.4 登记类动作全留痕；弱关联三 id 同 column register 形态）。
		_, _ = s.st.InsertAudit(store.AuditEntry{
			ProjectID: ref.ProjectID,
			ColumnID:  ref.ColumnID,
			Action:    store.AuditRoleRegister,
			Detail: fmt.Sprintf(`{"role":%q,"session":%q}`,
				role, strings.TrimSpace(req.Session)),
		})
	}
	code := http.StatusCreated
	status := "registered"
	if !created {
		code = http.StatusOK
		status = "already_registered"
	}
	resp := map[string]any{
		"id":         entry.ID,
		"role":       entry.Role,
		"session":    entry.Session,
		"created_at": entry.CreatedAt,
		"status":     status,
	}
	// 撤绑响应补句（M-58 审查 P2-1，Phase B T7；撤绑×绑定表交互口径 P2-6 定案）：
	// 空 session 请求且格已清空=本次为撤绑——提示位点欠账归格零丢失+绑定表独立
	// 不受影响+旧窗处置指路。撤绑判定=RegisteredWindowOf 已查不到（清空后置）。
	if sessName == "" && entry.Session == "" {
		if _, bound, _ := s.st.RegisteredWindowOf(ref.ProjectID, ref.ColumnID, role); !bound {
			resp["notice"] = "已撤绑 role 窗名（信箱 pending 归格不随窗名，位点欠账零丢失）；不动绑定表（绑定表独立权威）——旧窗请关窗或显式重声明"
		}
	}
	types.WriteData(w, code, resp)
}

// handleRoleList GET /api/v1/roles?project=&column=：该栏预登记清单（registry
// 面——sessions 存量历史不在本清单，见 ListKnownRoles 双轨并集）。
func (s *Server) handleRoleList(w http.ResponseWriter, r *http.Request) {
	projCode := strings.TrimSpace(r.URL.Query().Get("project"))
	colCode := strings.TrimSpace(r.URL.Query().Get("column"))
	ref, err := s.st.GetProjectColumnForSession(projCode, colCode)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	rows, err := s.st.ListRoleRegistry(ref.ProjectID, ref.ColumnID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if rows == nil {
		rows = []store.RoleRegistryEntry{}
	}
	types.WriteData(w, http.StatusOK, map[string]any{"roles": rows})
}

// roleNearbyHint 近邻候选提示（T3 投递端 target_not_found 附文）：-/_ 互换归一
// 变体命中→「形近格指认」首位（对家实案 executor-A↔executor_A 同款形态错根治
// 面）；无变体命中→回退该栏全清单（教学面）。known=ListKnownRoles 双轨并集。
func roleNearbyHint(target string, known []string) string {
	// 归一变体精确匹配：-↔_ 互换后命中即首位指认。
	normalized := strings.ReplaceAll(strings.ReplaceAll(target, "-", "_"), "_", "-")
	for _, k := range known {
		if k == normalized || strings.ReplaceAll(k, "_", "-") == strings.ReplaceAll(target, "_", "-") {
			return fmt.Sprintf("本栏目存在形近格 %q（-/_ 形态易混）——若目标为它请改投", k)
		}
	}
	// 无变体命中：全清单兜底。
	if len(known) == 0 {
		return "本栏目尚无任何已登记格"
	}
	return "本栏目已存在格：" + strings.Join(known, "、")
}
