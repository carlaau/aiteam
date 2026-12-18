package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"aiteam/internal/store"
	"aiteam/internal/types"
)

// identityBinding 身份解析中间件（M-60 Phase A，task-m60-bindings T2）：主轴=
// 「服务端绑定表+全通道自动加载」——AI 零记忆零传参，四参从「调用参数」降格为
// 「一次性声明+服务端登记」（方案 specs/2026-12-17-M60身份绑定机制 §一）。
//
//	⓪ 作用域：仅 /api/v1/ 前缀+请求携带窗凭据头（X-Aiteam-Host-Session）时介入；
//	  无凭据头完全透传（下游 400 missing_header 等现状零扰）；豁免面（健康检查/
//	  看板/系统动作，与 sessionHeartbeat 同表）不受扰——带凭据头也透传不解析；
//	① 解析链恒序（方案 §2.4，审查 P1-1 内解）：显式四参 > host id 绑定 > 硬错；
//	  - 显式四头齐=声明态：回显双头（Source: declared）+透传既有心跳链（零改动），
//	    「同请求成功」才 UpsertBinding（statusWriter 拦响应码，<400 才写——防心跳链
//	    404 脏绑定面）；声明即绑定=自动化的「第一次」（方案 §2.2：贴窗文本首调
//	    显式传一次即完成绑定，此后全通道自动）；
//	  - 显式不全=绑定解析态：GetBinding 命中→以绑定身份回填四请求头→既有心跳链
//	    照常（回填后链内零感知）；未命中→404 binding_not_found+教学句（形态分叉：
//	    子代理 id/字面量=「拒落表仅请求级解析」→显式传；普通未绑定=声明一次即绑定）；
//	  - 无凭据头+缺四头：400 missing_header 沿用（本中间件不介入，既有链行为）。
//	② 回显契约（Phase B hook 唯一契约源）：对介入请求响应头 X-Aiteam-Identity=
//	  <p>/<c>/<s>/<r> 四元组+X-Aiteam-Identity-Source: bound|declared——AI 每次可见
//	  「本次以谁身份执行」（机械闸，审查 P2-4：回显不对即显式传纠正=重绑自愈）。
//
// 挂链位置：bodyLimit → tokenAuth → identityBinding → sessionHeartbeat → mux
// （NewServer 组装固化——解析回填先于心跳链，回填身份即链的输入）。
func (s *Server) identityBinding(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ⓪ 作用域：非 /api/v1/ 前缀或无凭据头→完全透传；豁免面（带凭据头同样
		// 不受扰——豁免语义=无身份语义可挂，绑定解析不得使豁免面更严）→透传。
		hostID := strings.TrimSpace(r.Header.Get(types.HeaderAiteamHostSession))
		if !strings.HasPrefix(r.URL.Path, "/api/v1/") || hostID == "" || identityExempt(r.Method, r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		projCode := strings.TrimSpace(r.Header.Get(types.HeaderAiteamProject))
		colCode := strings.TrimSpace(r.Header.Get(types.HeaderAiteamColumn))
		sessName := strings.TrimSpace(r.Header.Get(types.HeaderAiteamSession))
		role := strings.TrimSpace(r.Header.Get(types.HeaderAiteamRole))

		// ① 声明态：显式四参齐全——回显+透传+成功后绑定。
		if projCode != "" && colCode != "" && sessName != "" && role != "" {
			w.Header().Set(types.HeaderAiteamIdentity,
				projCode+"/"+colCode+"/"+sessName+"/"+role)
			w.Header().Set(types.HeaderAiteamIdentitySource, "declared")
			sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(sw, r)
			if sw.status < 400 {
				// 声明即绑定（main-only 双闸内）：子代理 id/形态不合法/404 失败请求
				// 均不落表。写失败不影响已成功的响应（slog 留痕观测面）。
				if _, err := s.st.UpsertBinding(store.SessionBinding{
					HostSessionID: hostID,
					Project:       projCode, Column: colCode, Session: sessName, Role: role,
					RuntimeScope: "main",
				}, types.NowUTC()); err != nil {
					slog.Error("声明绑定写入失败", "err", err)
				}
			}
			return
		}

		// ① 绑定解析态：显式不全——GetBinding 两态。
		b, ok, err := s.st.GetBinding(hostID)
		if err != nil {
			slog.Error("绑定解析查询失败", "err", err)
			types.WriteError(w, http.StatusInternalServerError, types.CodeInternalError, "绑定解析查询失败")
			return
		}
		if !ok {
			detail := fmt.Sprintf("窗凭据 %q 尚无身份绑定（绑定表未命中）——首次调用请显式带身份四参（--project/--column/--session/--role），成功一次即自动绑定，此后该窗全通道自动加载零传参", hostID)
			if vErr := store.ValidateHostSessionID(hostID); vErr != nil {
				// 形态不合法（子代理 id/直配 ${ 字面量漏展开）：「仅请求级解析尝试，
				// 拒绝落表」（方案 §2.3，审查 P1-2）——教学句分叉指路显式传。
				detail = fmt.Sprintf("窗凭据形态不合法（%v）——不落绑定表，请显式传身份四参（--project/--column/--session/--role）", vErr)
			}
			types.WriteError(w, http.StatusNotFound, types.CodeBindingNotFound, detail)
			return
		}

		// ② 回显+回填：以绑定身份回填四请求头，既有心跳链零改动照常（链内从请求
		// 头取身份的现状不动——sender 记账/T4 联动即此自然结果）。
		w.Header().Set(types.HeaderAiteamIdentity,
			b.Project+"/"+b.Column+"/"+b.Session+"/"+b.Role)
		w.Header().Set(types.HeaderAiteamIdentitySource, "bound")
		r.Header.Set(types.HeaderAiteamProject, b.Project)
		r.Header.Set(types.HeaderAiteamColumn, b.Column)
		r.Header.Set(types.HeaderAiteamSession, b.Session)
		r.Header.Set(types.HeaderAiteamRole, b.Role)
		next.ServeHTTP(w, r)
	})
}

// identityExempt 绑定解析豁免判定（与 sessionHeartbeat 豁免面同表同语义——豁免
// 路径无身份语义可挂，带凭据头也不介入：健康检查/看板恒豁免写口/系统动作登记
// 自举/看板可选四头读口）。
func identityExempt(method, path string) bool {
	return heartbeatExemptPaths[path] ||
		boardAlwaysExemptPaths[path][method] ||
		heartbeatExemptSystemActions[path][method] ||
		(method == http.MethodPost && isColumnRegisterPath(path)) ||
		isBoardOptionalHeaderPath(method, path)
}

// statusWriter 响应码拦截（声明态「同请求成功才绑定」判定载体）：记录 handler
// 实际写出的状态码（不显式 WriteHeader 的 handler 隐式 200 以初值承载）。
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}
