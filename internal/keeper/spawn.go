// spawn.go —— 回合执行端 spawn 与结果判定（b1-spec R4.4~R4.9/AC4+AC5，M-44）：
// 起跑前置链（频控→cwd/可执行文件预检→读信→位点前置过滤）→DATA 目录与轻模板
// prompt 落档→模板实例化→环境注入→spawn→时限等待→结果判定落档。
//
// 契约要点（spec 锚）：
//   - R4.4 模板实例化=先按空格拆参数数组再逐元素替换占位符（拆分先于替换——
//     消息正文含空格/引号零转义面，{{MESSAGE}} 值整体落单 argv 元素）；参数
//     数组直接 exec（等价 shell:false）；消息正文 64KB 上限超限截断置 truncated
//     （成功回合也可截断，非失败分类）；
//   - R4.6 每坐标固定 DATA 目录（<db 目录>/keeper/<project>/<column>/<session>，
//     ZCODE_DATA_BASE_DIR）+环境白名单注入+keeper 三变量 AITEAM_SERVER/TOKEN/
//     BIN（BIN=keeper 自身 os.Executable()）；HOME/USERPROFILE=坐标隔离目录；
//     白名单外环境变量一律不透传；
//   - R4.7 run 时限到点杀整树（T5 起 ProcTree.KillTree 树杀语义——Windows Job
//     Object / Unix 进程组，见 proc.go）；
//   - R4.8 结果判定=解析 stdout JSON（--output-format json）：取 sessionId 存
//     cli_session_id（R6）；解析失败=failed(parse)；stdout 与 stderr 一并落档
//     同表（异常路径可能只有 stderr）。
//
// 失败分类优先序（R5.1 清单）：超时 > stdout 空（中断判定面：启动器只看
// stdout 即辨） > 非零退出 > parse > done。
package keeper

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"aiteam/internal/store"
)

// 上限与形态常量。
const (
	maxMessageBytes  = 64 * 1024 // 消息正文上限（R4.4，超限截断置 truncated）
	historyChunkSize = 500       // 历史接口单请求上限（store MaxHistoryLimit 同值）
	// maxHistRespBytes 历史接口响应体读取上限（P2-4 对齐修正）：读信区间 ≤500 条
	// ×服务端单条正文上限 256KB（internal/server handler_messages_send.go
	// maxMessageBodyBytes）=满额区间正文 125MiB；JSON 键名/转义/信封开销余量至
	// 256MiB——转义最坏 2× 膨胀（250MiB）仍在界内。原 64MiB 按「500×64KB 正文」
	// 估算与真实上限不符：满额响应被截断→解析失败→保持 queued 中断路径。
	maxHistRespBytes = 256 << 20
	maxArchivedBytes = 10 << 20 // stdout/stderr 落档上限（防失控子进程撑爆内存/库）
	// maxFailDetailBytes spawn 前置失败明细上限（P2-5）：fail_reason 只存 R5.1
	// 分类值，明细走 stderr 通道限长落库+日志——全量 argv（含消息正文与模板
	// 固定参数）零入档零入日志的脱敏面。
	maxFailDetailBytes = 2 << 10
	keeperDataRoot     = "keeper" // 每坐标 DATA 目录根段（<db 目录>/keeper/<p>/<c>/<s>）
	// isoLayout 服务端时间文本统一格式（types.NowUTC 同款 ISO8601 UTC 秒级——
	// 字典序=时间序，频控窗口 started_at 比较依赖同格式）。
	isoLayout = "2006-01-02T15:04:05Z"
)

// 失败分类常量（R5.1 清单逐字，落 keeper_runs.fail_reason 列）。fail_reason
// 恒分类值（精确匹配面）；诊断明细走 stderr 列限长（maxFailDetailBytes，P2-5）。
const (
	FailTimeout     = "超时"
	FailNonZeroExit = "非零退出"
	FailStdoutEmpty = "stdout 空"
	FailSpawn       = "spawn 失败"
	FailCwdMissing  = "cwd 丢失"
	FailExecMissing = "可执行文件不存在"
	FailParse       = "parse"
)

// histMessage 历史接口取回的单条消息（组文与位点过滤面）。
type histMessage struct {
	Seq      int64
	Kind     string // direct | bus | chat | receipt（位点维度归属依据）
	Level    string
	Body     string
	Sender   string // 发送方会话名（组文注记头 from=）
	Recalled bool   // 墓碑行（body 已被服务端剥空——零进 prompt）
}

// historyResponse #13 历史接口响应解析形状（handler_messages.go historyMessageData
// 逐键子集：seq/kind/level/body/sender.session/recalled）。
type historyResponse struct {
	Data struct {
		Messages []struct {
			Seq      int64  `json:"seq"`
			Kind     string `json:"kind"`
			Level    string `json:"level"`
			Body     string `json:"body"`
			Recalled bool   `json:"recalled"`
			Sender   struct {
				Session string `json:"session"`
			} `json:"sender"`
		} `json:"messages"`
	} `json:"data"`
}

// roundOutput 执行端 stdout JSON 解析形状（--output-format json 预期形态：
// response=回合结果、sessionId=续接会话 id（R6 消费））。
type roundOutput struct {
	Response  string `json:"response"`
	SessionID string `json:"sessionId"`
}

// executeRun 单回合执行（dispatch 出队后异步运行）：前置链→spawn→等待→判定
// 落档。任何路径恰一次 finish 出槽；读信失败行保持 queued（基础设施中断语义
// ——R5.2：非回合自身失败，等下一 tick 末尾 Dispatch 重新拉起，tick 间隔即天
// 然退避，不触发再调度防热循环）。
func (h *HitHandler) executeRun(coord KeeperTarget, run store.KeeperRun) {
	key := CoordinateKey(coord)
	redispatch := true
	defer func() { h.finish(key, redispatch) }()

	logf := h.logger.With(
		"run_id", run.ID, "event_seq", run.EventSeq,
		"project", coord.Project, "column", coord.Column,
		"session", coord.Session, "role", coord.Role)
	fail := func(reason, stderr string) {
		// 明细限长（P2-5）：fail_reason 只存分类值，明细（路径/argv 摘要/err）走
		// stderr 通道限长落库+日志。
		stderr = truncateUTF8(stderr, maxFailDetailBytes)
		if err := h.st.MarkKeeperRunFailed(run.ID, reason, "", stderr, false); err != nil {
			logf.Error("failed 迁移失败（行可能已终态）", "reason", reason, "err", err)
		}
		logf.Error("回合失败", "fail_reason", reason, "stderr", truncateDiag(stderr))
	}

	// ① 频控（R4.3）：起跑前核该坐标最近 1h 起跑数，达 max_runs_per_hour=
	// skipped(ratelimit) 留痕候裁不 spawn。计数查询失败放行（计数面不可用
	// 不阻塞消费——频控是放大风险缓解面，非正确性闸）。
	since := time.Now().UTC().Add(-time.Hour).Format(isoLayout)
	started, err := h.st.CountRunsStartedSince(coord.Project, coord.Column, coord.Session, coord.Role, since)
	if err != nil {
		logf.Warn("频控计数查询失败（放行本轮）", "err", err)
	} else if started >= h.cfg.MaxRunsPerHour {
		logf.Warn("超频命中——登记 skipped(ratelimit) 留痕候裁不 spawn",
			"started_1h", started, "limit", h.cfg.MaxRunsPerHour)
		if err := h.st.MarkKeeperRunSkipped(run.ID, store.KeeperSkippedRatelimit); err != nil {
			logf.Error("ratelimit 跳过登记失败", "err", err)
		}
		return
	}

	// ② cwd 预检（R4.8 spawn 前检：failed 分类 cwd 丢失）。
	if fi, err := os.Stat(coord.Cwd); err != nil || !fi.IsDir() {
		fail(FailCwdMissing, fmt.Sprintf("工作区目录不可用: cwd=%s err=%v", coord.Cwd, err))
		return
	}

	// ③ 可执行文件预检（模板首 token；LookPath 兼容 PATH 形态命令名）——实效
	//    模板=坐标级 override 优先（v0.5-b4 T6 role 分流），缺席回落主模板。
	tpl := h.templateFor(coord)
	exe := firstTemplateToken(tpl)
	if _, err := exec.LookPath(exe); err != nil {
		fail(FailExecMissing, fmt.Sprintf("可执行文件不可定位: exe=%s err=%v", exe, err))
		return
	}

	// ④ 读信（R4.1 历史接口区间请求——禁信箱 poll；总请求数最小化=按批次
	//    seq 区间分块）。失败=基础设施中断：行保持 queued 等下次事件重试。
	runnable := runnableSeqs(run.MessageSeqs)
	msgs, err := h.fetchMessages(coord, runnable)
	if err != nil {
		redispatch = false
		logf.Error("历史接口读信失败——回合保持 queued，下一 tick 末尾 Dispatch 重新拉起", "err", err)
		return
	}

	// ⑤ 起跑前置位点过滤（R4.3）：keeper 经 db_path 只读直查 ack_positions
	//    （信箱位点 consumer=角色+对话位点 chat:session:<id>；零 HTTP 零写）。
	//    已被前序回合消费（seq ≤ 位点值）的不再进 prompt；全已消费=skipped
	//    （consumed）零 spawn。
	mailboxPos, dialogPos := h.readPositions(coord)
	promptMsgs, consumed, recalled, missing := filterByPositions(msgs, runnable, mailboxPos, dialogPos)
	if missing > 0 {
		logf.Warn("部分可跑 seq 在历史接口缺失（防御面——出 prompt 留痕）", "missing", missing)
	}
	if len(promptMsgs) == 0 {
		if consumed == 0 && recalled == 0 {
			// 全部 seq 缺失=服务端数据异常（append-only 语义下不应发生）：
			// 按基础设施中断处理（同读信失败路径）。
			redispatch = false
			logf.Error("可跑 seq 全部缺失于历史接口——回合保持 queued，下一 tick 末尾 Dispatch 重新拉起")
			return
		}
		reason := store.KeeperSkippedConsumed
		if consumed == 0 {
			reason = store.KeeperSkippedRecalled // 全因读信期新撤回（正文已剥空）
		}
		logf.Warn("起跑前置过滤后无可跑消息——skipped 留痕零 spawn",
			"skipped_reason", reason, "consumed", consumed, "recalled", recalled)
		if err := h.st.MarkKeeperRunSkipped(run.ID, reason); err != nil {
			logf.Error("前置过滤跳过登记失败", "err", err)
		}
		return
	}

	// ⑥ 每坐标固定 DATA 目录+prompt 落档（R4.6：--resume 续接前提=同 DATA
	//    目录+同 cwd；持久留痕=逐事件 prompt 文件）。
	dataDir, homeDir := coordinateDirs(h.cfg, coord)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		fail(FailSpawn, fmt.Sprintf("建坐标 DATA 目录失败: dir=%s err=%v", dataDir, err))
		return
	}
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		fail(FailSpawn, fmt.Sprintf("建坐标隔离 HOME 目录失败: dir=%s err=%v", homeDir, err))
		return
	}
	promptPath := filepath.Join(dataDir, fmt.Sprintf("prompt-%d.md", run.EventSeq))
	if err := os.WriteFile(promptPath, []byte(buildPrompt(coord)), 0o644); err != nil {
		fail(FailSpawn, fmt.Sprintf("prompt 落档失败: path=%s err=%v", promptPath, err))
		return
	}

	// ⑦ 消息组文+64KB 截断（R4.4：truncated 独立标志，成功回合也可截断）。
	message, truncated := composeMessages(promptMsgs)

	// ⑧ 续接源取值+模板实例化（R6 续接面，b1-T6 接线）：cliSessionID=该坐标
	//    最近 done 回合的 cli_session_id——非空={{CLI_SESSION_ID}} 可选段生效
	//    （--resume <id> 显式续接）；空=可选段成对丢弃（首起形态）。查询失败不
	//    阻塞回合——按首起处理记日志降级（取值面可用性非正确性闸，同频控计数
	//    口径）；同坐标串行保证查询时点前序回合已终态。
	var cliSessionID string
	if id, found, err := h.st.LatestCliSessionByCoordinate(coord.Project, coord.Column, coord.Session, coord.Role); err != nil {
		logf.Warn("续接源查询失败——本回合按首起处理（可选段丢弃）", "err", err)
	} else if found {
		cliSessionID = id
	}
	argv := instantiateTemplate(tpl, templateValues{
		message:      message,
		cwd:          coord.Cwd,
		promptFile:   promptPath,
		cliSessionID: cliSessionID,
	})

	// ⑨ 环境注入（R4.6 白名单过滤+计算值优先，白名单外一律不透传）。
	childEnv := h.buildChildEnv(coord, dataDir, homeDir)
	if childEnv == nil {
		// 防御兜底（P1-1）：startTree 契约 nil=继承父环境——任何返回 nil 的路径
		// 一律降级为空切片（零注入），禁 keeper 全量环境透传子进程。
		childEnv = []string{}
	}

	// ⑩ spawn（参数数组直接 exec 等价 shell:false；cwd=坐标工作区）。进程树归组
	//    与树杀语义见 proc.go（Windows Job Object 挂起起跑→归组→恢复 / Unix
	//    setpgid 进程组——R5.3）。
	stdout, stderr := newCappedBuffer(maxArchivedBytes), newCappedBuffer(maxArchivedBytes)
	tree, err := startTree(argv, coord.Cwd, childEnv, stdout, stderr)
	if err != nil {
		// 明细只打 argv 摘要（P2-5：argv[0]+参数个数——argv[0]=模板首 token 不含
		// 占位符非正文；消息正文元素与模板固定参数零输出，防 --api-key 类参数
		// 明文落库落日志）。
		fail(FailSpawn, fmt.Sprintf("spawn 失败: argv0=%s argc=%d err=%v", argv[0], len(argv), err))
		return
	}
	if err := h.st.MarkKeeperRunRunning(run.ID, int64(tree.Pid())); err != nil {
		// running 迁移失败=登记面异常：终止刚起跑的进程树防不可管孤儿，再试
		// 失败迁移（best effort），出槽不复活。
		logf.Error("running 迁移失败——终止刚起跑进程树", "err", err)
		_ = tree.KillTree()
		_, _ = tree.Wait()
		tree.Release()
		fail(FailSpawn, fmt.Sprintf("running 迁移失败: %v", err))
		return
	}
	h.setTree(key, tree)
	defer h.clearTree(key)
	defer tree.Release()
	logf.Info("回合子进程已 spawn", "pid", tree.Pid(), "argv0", argv[0])

	// ⑪ 等待+run 时限（R4.7：deadline 到点 KillTree 杀整树——R5.3 树杀语义）。
	waitCh := make(chan procWaitResult, 1)
	go func() {
		code, err := tree.Wait()
		waitCh <- procWaitResult{code: code, err: err}
	}()
	var res procWaitResult
	timedOut := false
	deadline := time.NewTimer(time.Duration(h.cfg.RunTimeoutSeconds) * time.Second)
	defer deadline.Stop()
	select {
	case res = <-waitCh:
	case <-deadline.C:
		timedOut = true
		if err := tree.KillTree(); err != nil {
			logf.Warn("时限到点杀进程树失败", "pid", tree.Pid(), "err", err)
		}
		res = <-waitCh
	}

	// ⑫ 停机中断面（R5.5）：停机杀树后的 Wait 返回=基础设施中断（R5.2 非回合
	//    自身失败）——running→queued 重启续跑（保留 queued_at；cli_session_id
	//    恒空），不入失败分类，不触发再调度。
	if h.ctx.Err() != nil {
		redispatch = false
		logf.Warn("keeper 停机中断在途回合——树已杀，running→queued 重启续跑",
			"exit_code", res.code)
		if err := requeueInterruptedRun(h.st, run.ID); err != nil {
			logf.Error("停机重排队迁移失败", "err", err)
		}
		return
	}

	// ⑬ 结果判定（R4.8；优先序=超时 > stdout 空 > 非零退出 > parse > done）。
	stdoutText, stderrText := stdout.String(), stderr.String()
	switch {
	case timedOut:
		logf.Error("回合超时（时限到点杀进程树）", "timeout_seconds", h.cfg.RunTimeoutSeconds)
		h.failArchive(run.ID, FailTimeout, stdoutText, stderrText, truncated, logf)
	case stdoutText == "":
		// 中断判定面（R4.8 首条）：stdout 空+退出码——启动器只看 stdout 即辨。
		h.failArchive(run.ID, FailStdoutEmpty, stdoutText, stderrText, truncated, logf)
	case res.code != 0:
		logf.Error("回合非零退出", "exit_code", res.code,
			"stderr", truncateDiag(stderrText))
		h.failArchive(run.ID, FailNonZeroExit, stdoutText, stderrText, truncated, logf)
	default:
		var out roundOutput
		if err := json.Unmarshal([]byte(stdoutText), &out); err != nil ||
			(out.Response == "" && out.SessionID == "") {
			logf.Error("stdout JSON 解析失败", "stdout_head", truncateDiag(stdoutText), "err", err)
			h.failArchive(run.ID, FailParse, stdoutText, stderrText, truncated, logf)
			return
		}
		if err := h.st.MarkKeeperRunDone(run.ID, out.SessionID, stdoutText, stderrText, truncated); err != nil {
			logf.Error("done 迁移失败", "err", err)
			return
		}
		logf.Info("回合完成", "truncated", truncated, "cli_session_id", out.SessionID,
			"stdout_bytes", len(stdoutText), "stderr_bytes", len(stderrText))
	}
}

// failArchive failed 收尾统一入口（产物照常落档候裁——R5.1）。
func (h *HitHandler) failArchive(id int64, reason, stdout, stderr string, truncated bool, logf *slog.Logger) {
	if err := h.st.MarkKeeperRunFailed(id, reason, stdout, stderr, truncated); err != nil {
		logf.Error("failed 迁移失败（行可能已终态）", "reason", reason, "err", err)
	}
}

// fetchMessages 历史接口区间读信（R4.1）：按批次 seq 区间 [min, max+1) 分块
// 拉取（单请求 limit=500，总请求数最小化——区间形式而非逐条），返回批内 seq
// 的消息表。请求带坐标身份四头（b1-T6 实机回写：历史接口非心跳豁免端点，缺
// 四头=400 missing_header）。服务端 tombstone 行 body 剥空+recalled 标记
// （QueryHistory 读面语义）。
func (h *HitHandler) fetchMessages(coord KeeperTarget, seqs []int64) (map[int64]histMessage, error) {
	out := make(map[int64]histMessage, len(seqs))
	if len(seqs) == 0 {
		return out, nil
	}
	member := make(map[int64]struct{}, len(seqs))
	min, max := seqs[0], seqs[0]
	for _, s := range seqs {
		member[s] = struct{}{}
		if s < min {
			min = s
		}
		if s > max {
			max = s
		}
	}
	base := strings.TrimSuffix(h.cfg.Server, "/")
	cur := min
	for cur <= max {
		endpoint := fmt.Sprintf("%s/api/v1/messages?since_seq=%d&before_seq=%d&limit=%d&order=asc",
			base, cur, max+1, historyChunkSize)
		hr, err := h.historyGet(coord, endpoint)
		if err != nil {
			return nil, err
		}
		if len(hr.Data.Messages) == 0 {
			break // 区间无消息（seq 缺失=异常形态，调用方按 missing 计数留痕）
		}
		last := int64(0)
		for _, m := range hr.Data.Messages {
			if _, ok := member[m.Seq]; ok {
				out[m.Seq] = histMessage{
					Seq: m.Seq, Kind: m.Kind, Level: m.Level,
					Body: m.Body, Sender: m.Sender.Session, Recalled: m.Recalled,
				}
			}
			if m.Seq > last {
				last = m.Seq
			}
		}
		if last >= max {
			break
		}
		cur = last + 1 // 区间含 seq 空洞（AUTOINCREMENT 取号间隙）不碍收敛：续扫
	}
	return out, nil
}

// fetchGlobalMaxSeq 经历史接口取全局最大 seq（R4.2 基线自动取值：GET
// /api/v1/messages?limit=1&order=desc 首条 seq；空表=0。零写副作用——status
// 接口无全局最大 seq 字段，latest.seq 为信箱粒度口径不可用）。带坐标身份四头
// （同 fetchMessages，b1-T6 实机回写）。
func (h *HitHandler) fetchGlobalMaxSeq(coord KeeperTarget) (int64, error) {
	endpoint := strings.TrimSuffix(h.cfg.Server, "/") + "/api/v1/messages?limit=1&order=desc"
	hr, err := h.historyGet(coord, endpoint)
	if err != nil {
		return 0, err
	}
	if len(hr.Data.Messages) == 0 {
		return 0, nil
	}
	return hr.Data.Messages[0].Seq, nil
}

// historyGet 单次历史接口 GET（UA 横切——AC4③；带坐标身份四头——b1-T6 实机
// 回写：心跳中间件对非豁免端点强制四头，缺任一=400 missing_header；响应体限长
// 读取）。
func (h *HitHandler) historyGet(coord KeeperTarget, endpoint string) (historyResponse, error) {
	var out historyResponse
	resp, err := doRequestHeaders(h.ctx, h.httpc, h.cfg.Token, http.MethodGet, endpoint, identityHeaders(coord))
	if err != nil {
		return out, fmt.Errorf("历史接口请求失败: %w", err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxHistRespBytes))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return out, fmt.Errorf("历史接口 HTTP %d: %s", resp.StatusCode, truncateDiag(string(body)))
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf("历史接口响应解析失败: %w", err)
	}
	return out, nil
}

// filterByPositions 起跑前置位点过滤（R4.3）：信箱位点核 direct/bus、对话位点
// 核 chat/receipt（kind 经历史接口取原文获得——WatchHit 摘要无 kind 权威面）；
// seq ≤ 位点值=已被前序回合消费；读信期新撤回（recalled 标志，正文已剥空）
// 一并出 prompt。返回 prompt 消息集（seq 升序）与三类剔除计数。
func filterByPositions(msgs map[int64]histMessage, runnable []int64, mailboxPos, dialogPos int64) (
	prompt []histMessage, consumed, recalled, missing int) {
	sorted := append([]int64(nil), runnable...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	for _, s := range sorted {
		m, ok := msgs[s]
		if !ok {
			missing++
			continue
		}
		if m.Recalled {
			recalled++
			continue
		}
		pos := mailboxPos
		if m.Kind == "chat" || m.Kind == "receipt" {
			pos = dialogPos
		}
		if s <= pos {
			consumed++
			continue
		}
		prompt = append(prompt, m)
	}
	return prompt, consumed, recalled, missing
}

// runnableSeqs 事件行批内分类中的可跑 seq 清单。
func runnableSeqs(classes []store.SeqClass) []int64 {
	out := make([]int64, 0, len(classes))
	for _, c := range classes {
		if c.Class == store.SeqClassRunnable {
			out = append(out, c.Seq)
		}
	}
	return out
}

// coordinateDirs 每坐标固定目录派生（R4.6）：DATA 目录=<db 目录>/keeper/
// <project>/<column>/<session>（同 db_path 必同根——跨实例/跨重启稳定，E2E
// temp 实例与生产实例按库目录天然隔离）；隔离 HOME=DATA 目录内 home 子目录
// （非透传真实用户目录——research §3.3 批量隔离纪律）。
func coordinateDirs(cfg *KeeperConfig, t KeeperTarget) (dataDir, homeDir string) {
	root := filepath.Join(filepath.Dir(cfg.DBPath), keeperDataRoot)
	dataDir = filepath.Join(root, t.Project, t.Column, t.Session)
	homeDir = filepath.Join(dataDir, "home")
	return dataDir, homeDir
}

// templateFor 该坐标的实效命令行模板（v0.5-b4 T6 role 分流）：坐标级
// CommandTemplateOverride 非空=用覆盖模板，空=回落 config 主模板（executor
// 坐标零感知零迁移）。两模板占位符契约同套（ValidateConfig 逐坐标预检），
// executeRun 的首 token 预检与实例化均经本单源取值。
func (h *HitHandler) templateFor(coord KeeperTarget) string {
	if coord.CommandTemplateOverride != "" {
		return coord.CommandTemplateOverride
	}
	return h.cfg.CommandTemplate
}

// templateValues 模板占位符实例化值。
type templateValues struct {
	message      string // {{MESSAGE}}：组文消息正文（可跑子集）
	cwd          string // {{CWD}}：坐标工作区目录
	promptFile   string // {{PROMPT_FILE}}：轻模板 prompt 落档路径
	cliSessionID string // {{CLI_SESSION_ID}}：续接会话 id（R6——最近 done 回合落表值，空=可选段丢弃）
}

// instantiateTemplate 模板实例化（R4.4 拆分先于替换）：模板先按空格拆参数
// 数组，再逐元素替换占位符——消息正文含空格/引号/换行整体落单 argv 元素，
// 零转义面。{{CLI_SESSION_ID}} 可选段：值缺席（首起回合 cli_session_id 恒空）
// 时含该占位符的元素整段丢弃，且其紧邻前导「旗标元素」（以 - 开头且自身不含
// 占位符——值旗标成对形态，如 `--resume {{CLI_SESSION_ID}}`）一并丢弃，防悬空
// 旗标；值在场时正常替换。
func instantiateTemplate(tpl string, v templateValues) []string {
	fields := strings.Fields(tpl)
	out := make([]string, 0, len(fields))
	msgPh, cwdPh := "{{"+PlaceholderMessage+"}}", "{{"+PlaceholderCwd+"}}"
	pfPh, idPh := "{{"+PlaceholderPromptFile+"}}", "{{"+PlaceholderCliSessionID+"}}"
	for _, f := range fields {
		if v.cliSessionID == "" && strings.Contains(f, idPh) {
			// 可选段缺席：占位符元素丢弃；紧邻前导旗标成对丢弃（仅当其以 -
			// 开头且不含占位符——值已随占位符消失，旗标无意义）。
			if n := len(out); n > 0 && strings.HasPrefix(out[n-1], "-") && !strings.Contains(out[n-1], "{{") {
				out = out[:n-1]
			}
			continue
		}
		f = strings.ReplaceAll(f, msgPh, v.message)
		f = strings.ReplaceAll(f, cwdPh, v.cwd)
		f = strings.ReplaceAll(f, pfPh, v.promptFile)
		f = strings.ReplaceAll(f, idPh, v.cliSessionID)
		out = append(out, f)
	}
	return out
}

// firstTemplateToken 模板首 token（可执行文件预检面——拆分先于替换语义下首
// token 不含占位符）。
func firstTemplateToken(tpl string) string {
	fields := strings.Fields(tpl)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// ownedEnvKeys keeper 计算值专属键（值源=keeper 计算/cfg，禁系统环境透传）：
// HOME/USERPROFILE=坐标隔离目录（非透传真实用户目录，R4.6）、DATA 目录、
// keeper 三变量、provider 通道键（值=cfg.ProviderConfigPath 显式给——R1.1
// 「不写默认路径，杜绝回落到执行端用户级默认配置位」，cfg 缺席时该变量整体
// 不注入而非透传宿主环境值）。
var ownedEnvKeys = map[string]struct{}{
	"home":                                {},
	"userprofile":                         {},
	"zcode_data_base_dir":                 {},
	"aiteam_server":                       {},
	"aiteam_token":                        {},
	"aiteam_bin":                          {},
	"zcode_personal_provider_config_file": {},
}

// buildChildEnv 子进程环境注入（R4.6/R1.1）：白名单变量取值源三态——keeper
// 计算值（HOME/USERPROFILE=坐标隔离目录、ZCODE_DATA_BASE_DIR=坐标 DATA 目录、
// AITEAM_SERVER/TOKEN/BIN=keeper 连接参数与本体绝对路径）> cfg.ProviderConfigPath
// （ZCODE_PERSONAL_PROVIDER_CONFIG_FILE，cfg 缺席=该键不注入且不透传宿主值）
// > 系统环境透传（path 等基础项）。白名单外变量一律不透传；专属键占位后系统
// 环境同键不再透传；显式空白名单=零注入且恒返回非 nil 空切片（P1-1：nil 沿
// startTree 契约「nil=继承父环境」语义反转为 keeper 全量环境透传）。
func (h *HitHandler) buildChildEnv(coord KeeperTarget, dataDir, homeDir string) []string {
	allow := make(map[string]struct{}, len(h.cfg.EnvAllowlist))
	for _, n := range h.cfg.EnvAllowlist {
		allow[strings.ToLower(n)] = struct{}{}
	}
	computed := map[string]string{
		"home":                homeDir,
		"userprofile":         homeDir,
		"zcode_data_base_dir": dataDir,
		"aiteam_server":       h.cfg.Server,
		"aiteam_token":        h.cfg.Token,
	}
	// AITEAM_BIN=keeper 自身可执行文件（R4.6：HOME 隔离后回合内 AI 自跑 aiteam
	// 五命令经此变量定位本体；解析失败记日志不注入——极端形态）。
	if bin, err := os.Executable(); err == nil {
		computed["aiteam_bin"] = bin
	} else {
		h.logger.Warn("解析 keeper 自身可执行文件失败——AITEAM_BIN 不注入", "err", err)
	}
	if h.cfg.ProviderConfigPath != "" {
		computed["zcode_personal_provider_config_file"] = h.cfg.ProviderConfigPath
	}

	// out 恒非 nil（P1-1）：注入总元素 ≤ 白名单清单数（计算值命中与系统透传同
	// 键去重共占），容量按清单数起底；显式空白名单=零注入返回空切片。
	out := make([]string, 0, len(h.cfg.EnvAllowlist))
	seen := make(map[string]struct{}, len(h.cfg.EnvAllowlist))
	// ① 计算值优先（保白名单清单序注入）。
	for _, n := range h.cfg.EnvAllowlist {
		ln := strings.ToLower(n)
		v, ok := computed[ln]
		if !ok {
			continue
		}
		seen[ln] = struct{}{}
		out = append(out, n+"="+v)
	}
	// ② 系统环境透传（白名单命中；keeper 专属键除外——值缺失即整体缺席）。
	for _, kv := range os.Environ() {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		ln := strings.ToLower(kv[:i])
		if _, ok := allow[ln]; !ok {
			continue
		}
		if _, dup := seen[ln]; dup {
			continue
		}
		if _, owned := ownedEnvKeys[ln]; owned {
			continue // 专属键值缺席（如 provider 路径未配）=不透传宿主值
		}
		seen[ln] = struct{}{}
		out = append(out, kv)
	}
	return out
}

// cappedBuffer 限长写入缓冲（stdout/stderr 落档上限——失控子进程不撑爆内存/
// 库；超额静默截断，io.Writer 契约恒成功以免 exec 拷贝中断）。单写者（exec
// 拷贝 goroutine）+Wait 后读（happens-before），无锁。
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func newCappedBuffer(limit int) *cappedBuffer { return &cappedBuffer{limit: limit} }

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) <= c.limit {
		return c.buf.Write(p)
	}
	if room := c.limit - c.buf.Len(); room > 0 {
		c.buf.Write(p[:room])
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string { return c.buf.String() }
