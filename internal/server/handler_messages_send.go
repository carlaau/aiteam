package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"aiteam/internal/store"
	"aiteam/internal/types"
)

// 消息域 send 动作（端点 #9，B2-3；自 handler_messages.go 拆出——b2-spec §五
// 拆分预案：handler_messages.go 追加 #12/#13 后超 500 行，按动作拆文件。纯移动
// 零行为变更，共享 helper（rejectArchivedDomain/rejectArchivedColumn）留主文件）。

// maxMessageBodyBytes 消息正文上限 256KB（§2.2 #9「body(必填,≤256KB)」；1MB
// 整包防线由 bodyLimit 中间件先行，此处为消息级语义校验）。
const maxMessageBodyBytes = 256 << 10

// msgLevels level 白名单（DDL CHECK 枚举，§3.2 表 5；store.InsertMessage 同构
// 兜底，handler 前置拦截使非法 level 不产生域校验读往返）。
var msgLevels = []string{store.MessageLevelNormal, store.MessageLevelImportant, store.MessageLevelBlock}

// sendRequest 端点 #9 请求体（§2.2 #9 请求结构逐字段）：target 三形态（T5）
// ——direct={kind,column,role} / bus={kind} / chat={kind,session}；level 三级；
// body 必填 ≤256KB。发送方身份不进请求体（取身份四头，§2.2 #9「发送方身份
// 取自四头」）——created_at/seq 亦无此二键（服务端生成，未知字段解码忽略）。
type sendRequest struct {
	Target struct {
		Kind    string `json:"kind"`
		Column  string `json:"column"`  // direct：目标栏目 code（项目内唯一）
		Role    string `json:"role"`    // direct：目标角色
		Session string `json:"session"` // chat：目标会话名
		// Project 跨项目目标项目 code（b5-W2/FR9，§2.3 增量）：direct/chat 可选——
		// 缺省/空/null=本项目（AC9.4 项目内行为不变）；显式=发送方自身→按项目内
		// 路径（SP1，from_project 不落）；bus 与本键同给→400 param_invalid（§2.4）。
		Project string `json:"project,omitempty"`
	} `json:"target"`
	Level string `json:"level"`
	Body  string `json:"body"`
	// AllowNew 显式强投（M-55，task-target-register T3）：direct 目标 role 该栏
	// 从未出现时默认 404 target_not_found（错名新格当场 4xx+近邻候选）；本键 true
	// 跳过校验直投——预派场景兜底正路=总控先 role register 登记再发令，allow-new
	// 显式逃生不猜不回退（语义=「我确认要新建此格」）。缺省 false（wire 契约：
	// 旧客户端零感知，行为变化=用户可感知已呈批）。
	AllowNew bool `json:"allow_new,omitempty"`
}

// sendMessageData 端点 #9 响应 data（§2.2 #9 恰四字段：seq=全局唯一序号 AC5.1、
// created_at=服务端时间 AC5.4、level/kind 回显）。
type sendMessageData struct {
	Seq       int64  `json:"seq"`
	CreatedAt string `json:"created_at"`
	Level     string `json:"level"`
	Kind      string `json:"kind"`
}

// handleMessageSend 端点 #9 POST /api/v1/messages（§2.2 #9、§1.4 时序）：消息域
// 写路径心脏。流程=target 三形态解析（请求面校验）→ 发送方/目标域校验（存在+
// active，B2-T2 落点：动作端点判 archived 409）→ store.InsertMessage（§3.2 表 5
// 注 kind 归属规则的调用方：column_id/target 由本 handler 按形态算好传入）。
// b5-W2/FR9 增量：target.project 指向他项目时 direct/chat 按目标域解析，落行
// project_id/column_id=目标域+from_project=发送方 code（§6.3/§3.3）；项目内
// 路径行为逐字节不变（AC9.4）。
//
// DB 往返（b2-spec §七）：写路径单事务单往返=1 INSERT；读侧域校验 direct 同栏
// 目定向 1 条、bus 1 条、direct 跨栏目/chat 2 条（发送方域+目标域）；跨项目
// 再 +1 目标域读（§3.7 认可，单请求单目标域查询无 N+1）。
// 成功 201 {seq,created_at,level,kind}；不入审计（§3.2 audit_log 注——消息表
// 本身即审计）。
func (s *Server) handleMessageSend(w http.ResponseWriter, r *http.Request) {
	// ① 请求面校验（§2.2 #9）：bad_json/1MB 由 decodeJSONBody（MaxBytesReader）
	//    →level 白名单→body 非空→body 上限，全过才做域校验读（无效请求零读往返）。
	var req sendRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if !slices.Contains(msgLevels, req.Level) {
		types.WriteError(w, http.StatusBadRequest, types.CodeParamInvalid,
			fmt.Sprintf("level 须为 normal/important/block，得到 %q", req.Level))
		return
	}
	if strings.TrimSpace(req.Body) == "" {
		types.WriteError(w, http.StatusBadRequest, types.CodeBodyEmpty, "消息正文为空（body 必填）")
		return
	}
	if len(req.Body) > maxMessageBodyBytes {
		types.WriteError(w, http.StatusRequestEntityTooLarge, types.CodeBodyTooLarge,
			fmt.Sprintf("消息正文超过 256KB 上限（%d 字节）", len(req.Body)))
		return
	}

	// ② 发送方身份：四头经心跳中间件已校验非空+upsert 会话（session id 注入
	//    context）。TrimSpace 与中间件同口径（防头值带空白拼脏 label）。
	projCode := strings.TrimSpace(r.Header.Get(types.HeaderAiteamProject))
	colCode := strings.TrimSpace(r.Header.Get(types.HeaderAiteamColumn))

	// ③ 发送方域校验（存在+active）：存在性中间件步 ② 已保证（同请求内栏目
	//    行不可消失——无删除路径），查询错误理论不可达，走 writeStoreError 防御；
	//    archived 判定为本 handler 主责（B2-T2：中间件只挡不存在）。
	senderRef, err := s.st.GetProjectColumnForSession(projCode, colCode)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if rejectArchivedDomain(w, senderRef, projCode, colCode) {
		return
	}

	// ④ target 三形态解析+目标域校验（§3.2 表 5 注 kind 归属规则——handler
	//    负责按形态算 column_id/target 传 InsertMessage，store 纯落库不反推语义）。
	// 跨项目解析面（b5-W2/FR9，§6.3 冻结流程）：target.project 非空且≠发送方
	// 项目 code 才走目标域解析（=发送方自身→按项目内路径 SP1，from_project 不落）。
	// 项目内路径（不带 project 键/键=自身）走下方既有代码零变化（AC9.4）。
	var (
		in        store.MessageInput
		targetRef store.ProjectColumnRef // direct 实际落库域（=目标栏目；复用/重查件）
	)
	targetProj := strings.TrimSpace(req.Target.Project)
	crossProject := targetProj != "" && targetProj != projCode
	switch req.Target.Kind {
	case store.MessageKindDirect:
		// direct=目标栏目+目标角色（同项目内定位：以 X-Aiteam-Project 为域；
		// 跨项目定位：以 target.project 为域，§6.3）。
		targetCol := strings.TrimSpace(req.Target.Column)
		if targetCol == "" {
			types.WriteError(w, http.StatusBadRequest, types.CodeParamInvalid, "direct 形态须提供 target.column")
			return
		}
		role := strings.TrimSpace(req.Target.Role)
		if role == "" {
			types.WriteError(w, http.StatusBadRequest, types.CodeRoleInvalid, "direct 形态须提供 target.role（目标角色）")
			return
		}
		// 目标栏目所属项目：项目内=发送方项目；跨项目=目标项目（§6.3——direct
		// 用 GetProjectColumnForSession 一次查询判项目/栏目两层 404，错误文本
		// 「项目 X」「项目 X 栏目 Y」分层格式天然带目标 code，AC9.2）。
		resolveProj := projCode
		if crossProject {
			resolveProj = targetProj
		}
		targetRef = senderRef // 同栏目定向复用发送方域查询（省一条 SELECT）
		if resolveProj != projCode || targetCol != colCode {
			// 跨项目/跨栏目定向：目标域校验——ErrProjectNotFound/ErrColumnNotFound
			// →404（§2.2 #9 存在性优先于 archived：archived 前提是存在，404 判别
			// 在查询内先完成）。
			targetRef, err = s.st.GetProjectColumnForSession(resolveProj, targetCol)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			if rejectArchivedDomain(w, targetRef, resolveProj, targetCol) {
				return
			}
		}
		// 投递端格预登记校验（M-55，task-target-register T3）：目标 role 在目标栏
		// registry∪sessions 从未出现 → 404 target_not_found+近邻候选（-/_ 归一变体
		// 命中指认，对家实案 executor-A↔executor_A 同款形态错根治面；无变体命中
		// 回退该栏全清单教学）+--allow-new 教学句；allow_new=true 显式强投跳过
		// （不猜不回退，预派场景总控正路=先 role register）。位置=目标域校验后、
		// agent_conflict 之前（未登记格无从谈格内冲突）；bus/chat 分支不拦（bus 无
		// 目标角色、chat 定点到具体会话行，本就不同消费语义）。
		if !req.AllowNew {
			known, err := s.st.RoleKnown(targetRef.ProjectID, targetRef.ColumnID, role)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			if !known {
				knownRoles, listErr := s.st.ListKnownRoles(targetRef.ProjectID, targetRef.ColumnID)
				if listErr != nil {
					s.writeStoreError(w, listErr)
					return
				}
				types.WriteError(w, http.StatusNotFound, types.CodeTargetNotFound,
					fmt.Sprintf("目标 role %q 在栏目 %s 未预登记（该 role 该栏从未出现）——%s；预派新格正路=总控先 aiteam role register 登记再发令，确认新建走 --allow-new 显式强投",
						role, targetCol, roleNearbyHint(role, knownRoles)))
				return
			}
		}
		// agent_conflict 拦截（2026-10-03 增补令·role 规约闸，技术设计 §2.2 #9
		// 已同步）：目标 (column,role) 格子存在 ≥2 个活会话 → 409 拒投+列活
		// 会话名+教学语。位置=域校验后、InsertMessage 前；活性判定与心跳同口径
		// （store ListAliveSessionNames，JOIN projects 取项目级阈值）。bus/chat
		// 分支不拦（bus 无目标角色、chat 定点到具体会话——多人共格的乱源只在
		// role 定向投递）。
		//
		// 「含自己在格子」读法留痕：增补令字面「目标 (column,role) 存在 ≥2 个
		// 活会话」未排除发送方自己——direct 发给自己所在格子时，发送方会话
		// （中间件本请求已 upsert、last_seen=now 恒活）计入格子活会话数，照
		// 字面实现；单活（含仅自己）/零活格子零影响。
		//
		// 并发窗口说明：本 COUNT 与 ⑤ INSERT 非原子（并发请求的中间件 upsert
		// 新会话与本判定之间理论竞窗）——本拦截是教学式防呆（引导个体化命名
		// 或改用 --bus）而非强一致约束，竞窗内极小概率漏拦可接受，不加锁不
		// 升事务。查询域=targetRef.ProjectID（目标栏目所属项目：项目内与
		// senderRef 恒等——direct 目标栏目总在发送方项目内；跨项目=目标项目，
		// b5-W2 硬约束：拦截按目标域生效）。
		alive, err := s.st.ListAliveSessionNames(targetRef.ProjectID, targetRef.ColumnID, role,
			types.NowUTC(), s.cfg.Session.HeartbeatTimeoutSec)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		if len(alive) >= 2 {
			// 跨项目补目标项目前缀（b5-W2 收口·任务 2 质量审留账）：项目内文案
			// 「目标 栏目/角色 格子…」逐字节不变（AC9.4）；跨项目「目标项目 X 栏目
			// Y/角色 格子…」指明目标域（同 chat 未命中文案的前缀形态——同 code
			// 栏目跨项目歧义时定位失败方）。
			// b2-T2/R4（M-35②）追加清障段：既有主体（格子+数量+名单+教学语）句式
			// 稳定零改写，仅在其后拼 agentConflictClearing 产出的逐会话「最后活跃/
			// 预计过期」段+旧窗哨兵机制提示句（追加不重写，AC9.4 主体锚由
			// TestSendDirectAgentConflictClearingHint 逐字节锚定）。
			cell := fmt.Sprintf("目标 %s/%s 格子", targetCol, role)
			if crossProject {
				cell = fmt.Sprintf("目标项目 %s 栏目 %s/%s 格子", resolveProj, targetCol, role)
			}
			names := make([]string, len(alive))
			for i, a := range alive {
				names[i] = a.Name
			}
			// 自指提示（b2-T7/M-43②）：发送方 id=sessionIDFromCtx（心跳中间件
			// 本请求刚 upsert 进来的会话行，⑤ 落库归因同源注入面），按会话 id
			// 精确判定名单是否含发送方自己——上文「含自己在格子」读法（发送方
			// 计入格子活会话数）的用户可见半面：格里有自己却不知何故，此处教学。
			// 跨项目变体目标域内的同名行是独立 sessions 行（id≠发送方 id）不触发
			// （红笔锚 3 守，禁按名字判定）；名单不含发送方 → selfHint 空串，
			// 文案与现状逐字节不变（红笔锚 2 守）。拼接位置=教学语主体之后、
			// agentConflictClearing 逐会话清障段之前（教学语族相邻，clearing
			// 明细保持最尾）。
			senderID := sessionIDFromCtx(r.Context())
			selfHint := ""
			for _, a := range alive {
				if a.ID == senderID {
					selfHint = fmt.Sprintf("；名单中 %s 是你本次 --column 声明注册进来的；若本意是跨栏目投递请改用 --bus（或 --to-column）", a.Name)
					break
				}
			}
			types.WriteError(w, http.StatusConflict, types.CodeAgentConflict,
				fmt.Sprintf("%s存在 %d 个活会话（%s），请个体化命名 executor_<标识> 或改用 --bus 广播%s%s",
					cell, len(alive), strings.Join(names, "、"), selfHint, agentConflictClearing(alive)))
			return
		}
		in = store.MessageInput{Kind: store.MessageKindDirect, ColumnID: targetRef.ColumnID, TargetRole: role}
		if crossProject {
			// 落库换目标域（§3.3）：project_id=目标项目、from_project=发送方
			// 项目 code（AC9.3；项目内路径两值均零变化——⑤ 才补 senderRef.ProjectID）。
			in.ProjectID = targetRef.ProjectID
			in.FromProject = projCode
		}
	case store.MessageKindBus:
		// bus=发送方所在栏目（审计锚点，§3.2 表 5 注），无目标参数——bus+project
		// 同给→400 param_invalid（§2.4：bus 是发送方栏目广播语义，无目标项目域
		// 可锚，b5-W2 拦点裁定在 bus case 内）。
		if targetProj != "" {
			types.WriteError(w, http.StatusBadRequest, types.CodeParamInvalid,
				"bus 形态不支持 target.project（bus=发送方所在栏目广播，跨项目定向请用 direct/chat）")
			return
		}
		in = store.MessageInput{Kind: store.MessageKindBus, ColumnID: senderRef.ColumnID}
	case store.MessageKindChat:
		// chat=目标会话栏目+target_session_id；目标会话必须已注册（sessions
		// 有该 name 的行，§2.2 #9——以 X-Aiteam-Project 为域；跨项目以
		// target.project 为域，§6.3：GetProjectByCode 判项目层 404/archived 后按
		// 目标 projectID 解析会话）。
		targetSess := strings.TrimSpace(req.Target.Session)
		if targetSess == "" {
			types.WriteError(w, http.StatusBadRequest, types.CodeParamInvalid, "chat 形态须提供 target.session（目标会话名）")
			return
		}
		sessProjID := senderRef.ProjectID // 会话解析域（项目内=发送方项目）
		sessProjCode := projCode
		if crossProject {
			tp, err := s.st.GetProjectByCode(targetProj)
			if err != nil {
				s.writeStoreError(w, err) // ErrProjectNotFound→404 project_not_found（既有映射）
				return
			}
			// 目标项目层 archived→409：ref 只填项目段（栏目段零值≠archived 不误拦，
			// 复用 rejectArchivedDomain 单点格式）；栏目层随 GetSessionByName 带回后判。
			if rejectArchivedDomain(w, store.ProjectColumnRef{ProjectStatus: tp.Status}, targetProj, "") {
				return
			}
			sessProjID = tp.ID
			sessProjCode = targetProj
		}
		// M-42 偏好锚选择（解析时发送方所在栏优先匹配）：项目内变体=发送方所在
		// 栏（senderRef.ColumnID——同名会话多栏注册时，发送方栏内同名行即意图
		// 目标）；跨项目变体发送方栏不在目标项目域 → prefer=0 无偏好锚（全项目
		// 同名多行直接 409 歧义）。往返账：偏好命中 1 SELECT 零变化；仅未命中
		// 路径 +1 SELECT（见 store GetSessionByName doc）。
		prefer := int64(0)
		if !crossProject {
			prefer = senderRef.ColumnID
		}
		target, err := s.st.GetSessionByName(sessProjID, prefer, targetSess)
		// M-42 消歧语义：同名多行且偏好锚未命中 → 409 session_ambiguous 显式
		// 报错（不再静默取最早行——旧病灶=watch 哨兵 chat 命中静默失效）。特判
		// 在 ErrSessionNotFound 之外（两错误互斥：歧义=同名存在多行，未注册=
		// 不存在，语义分立——409 不用 404 的理由见 types CodeSessionAmbiguous 注）；
		// 拒绝发生在目标解析步、InsertMessage 前（拒绝不落库）。文案风格对齐
		// agent_conflict 名单「、」join（ambiguousRefsList 单点渲染）。
		var amb *store.AmbiguousSessionError
		if errors.As(err, &amb) {
			if crossProject {
				types.WriteError(w, http.StatusConflict, types.CodeSessionAmbiguous,
					fmt.Sprintf("目标项目 %s 内会话 %s 存在 %d 个同名会话（%s）——请先治理同名会话行（或改用 direct 定向）",
						targetProj, targetSess, len(amb.Refs), ambiguousRefsList(amb)))
			} else {
				types.WriteError(w, http.StatusConflict, types.CodeSessionAmbiguous,
					fmt.Sprintf("目标会话 %s 在项目内存在 %d 个同名会话（%s），且发送方栏目 %s 内无同名行——请先治理同名会话行（或改用 direct --to-role 定向）",
						targetSess, len(amb.Refs), ambiguousRefsList(amb), colCode))
			}
			return
		}
		if errors.Is(err, store.ErrSessionNotFound) {
			// b4-T3/R3 近邻建议段：目标域会话名清单（≤5，`名称@role`，chatNearbyHint）
			// 追加在既有文案后；零近邻零段（文案与现状逐字节同）。建议域裁量留痕
			// （spec 裁量②「目标栏目内」的落地口径）：chat target 无栏目键（§2.2 #9
			// 只带 session，CLI 亦键缺省不虚构），未命中时会话所属栏目不可知——项目内
			// 变体取发送方所在栏目（解析域内唯一可知栏目锚；同栏目协作=动因主场景，
			// 总控 executor_A/executor-A 两连错即同栏目，「不跨栏目」字面成立）；跨项目
			// 变体发送方栏目在 A 域不属解析域，退化为目标项目全域（「不跨项目」仍
			// 成立）。清单全量不判活（失联/历史会话名对纠名同样有参考价值，见 store
			// ListSessionNamesForHint 注）。
			hintDomain, hintColID := "项目", int64(0)
			if !crossProject {
				hintDomain = "栏目 " + colCode
				hintColID = senderRef.ColumnID
			}
			hint := s.chatNearbyHint(sessProjID, hintColID, hintDomain)
			// 跨项目未命中文案补目标项目前缀（spec W2⑤——同 code 会话跨项目
			// 歧义时指明域）；项目内文案逐字节不变（AC9.4）。
			if crossProject {
				types.WriteError(w, http.StatusNotFound, types.CodeTargetSessionNotFound,
					"目标项目 "+targetProj+" 无会话 "+targetSess+hint)
			} else {
				types.WriteError(w, http.StatusNotFound, types.CodeTargetSessionNotFound, "目标会话未注册: "+targetSess+hint)
			}
			return
		}
		if err != nil {
			s.writeStoreError(w, err) // 非「不存在」类错误→default 500+日志
			return
		}
		// 目标会话所属栏目 archived → 409 column_archived（AC2.3，与 direct 目标
		// 栏目同语义；status 随 GetSessionByName 同一查询带回，免第二次域读往返
		// ——B2-3 修复：缺失此判时消息落进 archived 栏目且 poll 可拉，与 direct
		// 行为不对称。项目级 archived：项目内=发送方项目 ③ 已拒；跨项目=目标项目
		// 上方已拒——两层均前置，此处只余栏目层）。
		if rejectArchivedColumn(w, target.ColumnStatus, sessProjCode, target.ColumnCode) {
			return
		}
		in = store.MessageInput{Kind: store.MessageKindChat, ColumnID: target.ColumnID, TargetSessionID: target.ID}
		if crossProject {
			// 落库换目标域（§3.3）：project_id=目标项目、from_project=发送方
			// 项目 code（AC9.3；chat 的 column_id=target.ColumnID 已是 B 域栏目）。
			in.ProjectID = sessProjID
			in.FromProject = projCode
		}
	default:
		types.WriteError(w, http.StatusBadRequest, types.CodeParamInvalid,
			fmt.Sprintf("target.kind 须为 direct/bus/chat，得到 %q", req.Target.Kind))
		return
	}

	// ⑤ 落库（1 INSERT 单往返，b2-spec §七）：seq/created_at 服务端生成；
	//    sender 身份=context 会话 id+四头拼 label（恒等免查，见 senderLabel）。
	//    落库项目域：项目内=发送方项目（零变化）；跨项目=目标项目（§3.3——
	//    direct/chat 分支已写 in.ProjectID，此处不覆盖）。
	if !crossProject {
		in.ProjectID = senderRef.ProjectID
	}
	in.SenderSessionID = sessionIDFromCtx(r.Context())
	in.SenderLabel = senderLabel(r)
	in.Level = req.Level
	in.Body = req.Body
	m, err := s.st.InsertMessage(in)
	if err != nil {
		// ErrMessageInvalid→400 param_invalid（store 数据面兜底，handler ①已拦
		// 主责场景）；其余（FK 等）经既有映射/500 兜底。
		s.writeStoreError(w, err)
		return
	}
	types.WriteData(w, http.StatusCreated, sendMessageData{
		Seq: m.Seq, CreatedAt: m.CreatedAt, Level: m.Level, Kind: m.Kind,
	})
}

// chatNearbyHint chat 404 近邻建议段文案（b4-T3/R3）：「；<domain> 内会话:
// a@role、b@role」（≤5，store ListSessionNamesForHint s.id 注册序）——domain=
// 域措辞（项目内「栏目 <code>」/跨项目「项目」，调用方注入）。零近邻返回
// 空串（调用方文案与现状逐字节同，非错误不落日志）；查询失败同返回空串但
// 吞错留 WARN 观测面——对齐 cross_grid_hint 装配降级留痕惯例（460c01c 审查
// 修：辅助尽力面降级零可观测性则不可诊断），行为不变不反噬主 404 语义。
func (s *Server) chatNearbyHint(projectID, columnID int64, domain string) string {
	names, err := s.st.ListSessionNamesForHint(projectID, columnID, 5)
	if err != nil {
		slog.Warn("chat 近邻建议段装配降级", "err", err)
		return ""
	}
	if len(names) == 0 {
		return ""
	}
	items := make([]string, len(names))
	for i, n := range names {
		items[i] = n.Name + "@" + n.Role
	}
	return "；" + domain + " 内会话: " + strings.Join(items, "、")
}

// senderLabel 发送方冗余显示串（§3.2 表 5：'controller-A@05' 格式）。两段取
// 身份四头（TrimSpace 后与库中行恒等——sessions 行的 name 即四头 session 值、
// 栏目 code 即四头 column 值，中间件 upsert 以此二值为幂等键不改写），免查
// sessions 行、send 主路径零额外读往返（perf 默认纪律：逐行查库是例外）。
// #12 receipt handler 的 receipt_by 同款知情权衡（见其 ⑥ 步注释）。
func senderLabel(r *http.Request) string {
	return strings.TrimSpace(r.Header.Get(types.HeaderAiteamSession)) + "@" +
		strings.TrimSpace(r.Header.Get(types.HeaderAiteamColumn))
}

// agentConflictClearing 409 agent_conflict 清障段（b2-T2/R4，M-35②）：既有主体
// （格子+数量+名单+个体化命名/bus 建议）由调用方原样拼装、句式稳定零改写，本函数
// 仅产追加后缀——活会话逐个「最后活跃 <Ns/Nm> 前、预计 <eta> 后过期」（eta=项目
// 级失联阈值−已活秒数；两值均由 ListAliveSessionNames 于判活同一条查询带回，与
// 判活口径零漂移）+尾附机制提示句（spec §二.R4 原文——被遗忘旧窗哨兵持续续心跳
// 是「永活不清障」的常见根源，教学说明指向关旧窗）。会话顺序=store 返回的 s.id
// 稳定序，与主体名单顺序一致。
func agentConflictClearing(alive []store.AliveSession) string {
	var b strings.Builder
	for _, a := range alive {
		b.WriteString(fmt.Sprintf("；%s 最后活跃 %s 前、预计 %s 后过期",
			a.Name, fmtHeartbeatDur(a.ElapsedSec), fmtHeartbeatDur(a.TimeoutSec-a.ElapsedSec)))
	}
	b.WriteString("。活=失联阈值内（项目级可调）；被遗忘的旧窗哨兵仍在跑会持续续心跳不过期——关旧窗即自然过期")
	return b.String()
}

// fmtHeartbeatDur 心跳时长人类可读简写（spec「<Ns/Nm>」口径）：<60s 逐秒；
// ≥60s 截断至分（整数除法向下截断，非四舍五入——90s=1m、599s=9m；失联阈值
// 典型 15m 量级，分以下的秒精度对清障决策无信息量）。
func fmtHeartbeatDur(sec int) string {
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm", sec/60)
}
