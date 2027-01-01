// sentinel_evidence.go —— v0.6-M63 W-A T2/T3 server 层哨兵证据分级（best-effort 查岗）：
// 三重核对（①hostname 与 serve 同机 strings.EqualFold——Windows 主机名大小写不敏感
// 语义防御；②pid 进程存活；③进程创建时刻 ≤ 哨兵行 started_at——防 pid 复用误判，
// 「误 verified=把会自愈的错变成不自愈的错」）全过才 verified；任一不过（同机但
// 真身存疑/已死）→ degraded；跨机/pid 缺失/核验异常 → residual（仅 ping 证据，
// 现行为等价——红线 5 跨机形态行为等价现状=residual 显式声明）。
//
// 分层裁定（P1-6）：evidence 计算落 server 层装配面（BuildOverview 返回后逐行
// augment），OS 系统调用 helper 以 build-tag 双文件隔离（proccheck_windows.go /
// proccheck_other.go——proc_windows/proc_unix 先例）；store 层零 OS 调用（纯 SQL
// 域+GOOS=linux 红线）。serve 侧 alive 计算主链（幂等命中/注册冲突判定）保持 ping
// 新鲜度不变——查岗只作证据分级与显式化，不改注册语义（M-42/55/58 已闸面零回归）。
//
// 往返账预估：每 status 请求哨兵数×1 次 OpenProcess（微秒级，量级可接受）。
package server

import (
	"os"
	"strings"
	"time"

	"aiteam/internal/store"
)

// evidence 枚举（wire 面三值恒定；装配零值=""仅在 store 直调场景出现——
// server 端点链 augment 后恒为三枚举之一）。
const (
	evidenceVerified = "verified"
	evidenceDegraded = "degraded"
	evidenceResidual = "residual"
)

// osHostname hostname 测试注入 seam（候裁 g）：生产=os.Hostname()，测试替换包级
// 变量——禁临场加 flag 破缺省面。
var osHostname = os.Hostname

// probeProcInfo 查岗 helper 注入位（build-tag 双文件各给缺省实现，测试替换桩）：
// 返回 (进程创建时刻, 存活)；创建时刻零值=不可读（核验异常分支）。
var probeProcInfo = probeProcInfoImpl

// classifySentinelEvidence 三重核对分类（单源纯函数，装配面与测试共用）：
// 参数=哨兵行数据面（pid/hostname/startedAt——store ListSentinelsWithLiveness 带出）
// 与 serve 自身 hostname（同机判定基准）。startedAt 不可解析=核验异常 → residual。
func classifySentinelEvidence(pid int64, hostname, startedAt string, serveHostname string) string {
	if pid <= 0 || hostname == "" {
		return evidenceResidual // 身份面缺失（存量行/缺省注册）=仅 ping 证据
	}
	if serveHostname == "" || !strings.EqualFold(hostname, serveHostname) {
		return evidenceResidual // 跨机（或 serve 自身主机名不可得）——查岗无从核
	}
	createdAt, alive := probeProcInfo(int(pid))
	if !alive {
		return evidenceDegraded // 同机真身已死（kill -9 残值窗形态）
	}
	if createdAt.IsZero() {
		return evidenceResidual // 创建时刻不可读=核验异常（平台限制面，保守降级）
	}
	started, err := time.Parse(time.RFC3339, startedAt)
	if err != nil || started.IsZero() {
		return evidenceResidual // started_at 不可解析=核验异常
	}
	// 秒粒度对齐比较（v0.6.0 生产校准异常根治——总控哨兵实证：pid 活+hostname 同机
	// +ping 新鲜恒 degraded）：createdAt=纳秒精度（Windows Filetime）而 started_at=
	// NowUTC 秒级截断（timeLayoutISO8601Z）——keeper spawn 的 watch 起跑到注册
	// 亚秒窗内，started_at=T0（截断）而 createdAt=T0.8，createdAt.After(started)
	// 把亚秒序倒挂误判成 pid 复用形态。双方对齐到秒粒度：创建秒>注册秒才判复用
	// ——复用形态=跨秒以上量级（进程重启后分钟/小时级），对齐不回退拦截；亚秒
	// 倒挂=正常形态（进程先存在才注册，同秒内创建不可能晚于注册一个整秒以上；
	// 同秒内创建>注册仅 pid 复用恰落同秒的极小概率面，下一 ping 周期仍可判）。
	if createdAt.Truncate(time.Second).After(started.Truncate(time.Second)) {
		return evidenceDegraded // pid 复用形态：创建时刻晚于 started_at——真身存疑不 verified
	}
	return evidenceVerified // 三重全过
}

// evidenceRank 证据强度序（verified>degraded>residual；未知串=0 保守最低档）——
// 信箱行多哨兵合并「最强证据优先」的排序基准。
func evidenceRank(e string) int {
	switch e {
	case evidenceVerified:
		return 3
	case evidenceDegraded:
		return 2
	case evidenceResidual:
		return 1
	}
	return 0
}

// augmentSentinelEvidence status overview 装配后证据分级 augment（装配面——
// handleStatus 与看板同源单点）：①sessions[].sentinels[] 逐行 classify 填 evidence；
// ②mailboxes[].sentinel_detail 合并视图=同信箱（项目+栏目+role）全部哨兵行最强
// 证据优先（verified>degraded>residual），同证据强度取哨兵 id 最小（稳定可测）。
// sentinel 三态字符串键不触碰（watchdog.sh:129 字面计数兼容锚+JSON alive 保留零变化）。
func (s *Server) augmentSentinelEvidence(ov *store.Overview) {
	host, err := osHostname()
	if err != nil || host == "" {
		host = "" // serve 自身主机名不可得=同机判定无从核——全行 residual（保守）
	}
	for pi := range ov.Projects {
		p := &ov.Projects[pi]
		for si := range p.Sessions {
			se := &p.Sessions[si]
			for xi := range se.Sentinels {
				row := &se.Sentinels[xi]
				row.Evidence = classifySentinelEvidence(row.Pid, row.Hostname, row.StartedAt, host)
			}
		}
		for ci := range p.Columns {
			col := &p.Columns[ci]
			for mi := range col.Mailboxes {
				mb := &col.Mailboxes[mi]
				if mb.Sentinel == "none" {
					continue // 无行信箱零 detail（omitempty 缺省不出键）
				}
				if best := strongestSentinelRow(p, col, mb); best != nil {
					mb.SentinelDetail = &store.MailboxSentinelDetail{
						Pid:        best.Pid,
						Hostname:   best.Hostname,
						LastPingAt: best.LastPingAt,
						AgeSec:     best.AgeSec,
						Evidence:   best.Evidence,
					}
				}
			}
		}
	}
}

// strongestSentinelRow 同信箱最强证据代表行：遍历本项目全部会话的哨兵行，匹配
// （栏目 code+信箱 role），按 evidenceRank 取最强、同强度取 id 最小。
func strongestSentinelRow(p *store.ProjectOverview, col *store.ColumnOverview, mb *store.MailboxOverview) *store.SessionSentinel {
	var best *store.SessionSentinel
	for si := range p.Sessions {
		se := &p.Sessions[si]
		if se.Column != col.Code {
			continue
		}
		for xi := range se.Sentinels {
			row := &se.Sentinels[xi]
			if row.Role != mb.Role {
				continue
			}
			if best == nil ||
				evidenceRank(row.Evidence) > evidenceRank(best.Evidence) ||
				(evidenceRank(row.Evidence) == evidenceRank(best.Evidence) && row.ID < best.ID) {
				best = row
			}
		}
	}
	return best
}
