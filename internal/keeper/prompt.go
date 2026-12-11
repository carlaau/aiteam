// prompt.go —— 轻模板六段组文与消息组文（b1-spec R7.3/R4.4，M-44）。
//
// 六段骨架冻结（R7.3，b1 定型）：①身份四参+工作区路径 ②第一读链指引
// （.aiteam/onboarding.md「五、接入指引」节+AGENTS.md aiteam 区块）③消费规则
// （poll→按 level 分级响应→ack→回执）④两句纪律句逐字（R7.2 定稿全文）⑤回归
// 红线（输出脱敏/禁 push/禁发布面操作）⑥回执契约（send --to-role controller+
// 连接参数显式给）。实现只做占位符实例化，不改段落结构与纪律句措辞。
//
// 纪律句与 b1 模板面（docs/planning/_template/onboarding.md，T6 落位）同源
// 逐字——措辞零漂移由 TestDisciplineLinesVerbatim 锚定（AC10 grep 锚同源）。
package keeper

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// DisciplineSentinelLine 纪律句①（R7.2 定稿全文逐字）：AI 禁动哨兵分界句。
const DisciplineSentinelLine = "本坐标若入 keeper 管辖（判定见 `.aiteam/keeper-managed.json` 声明文件），" +
	"哨兵挂载/重挂/顶替全部由 keeper 进程承担，AI 禁动哨兵（禁挂/禁 `--force`/禁杀）；" +
	"未入管辖按本节其余条目自挂履职。"

// DisciplineNoResidentLine 纪律句②（R7.2 定稿全文逐字）：禁常驻后台任务句。
const DisciplineNoResidentLine = "无人值守回合内禁挂任何常驻后台任务（watch/长 sleep/开发服务器）" +
	"——回合内工作必须可退出，处理毕即结束。"

// buildPrompt 轻模板六段组文（R7.3 骨架逐段）：落档 {{PROMPT_FILE}} 路径，
// 命中消息正文经 {{MESSAGE}} 参数携带（两者分离——prompt 为纪律/契约面，消息
// 为数据面，执行端自行组合）。
func buildPrompt(t KeeperTarget) string {
	var b strings.Builder
	b.WriteString("# aiteam 无人值守回合（keeper 拉起）\n\n")

	// ① 身份四参+工作区路径。
	b.WriteString("## 一、身份与工作区\n")
	fmt.Fprintf(&b, "- project: %s\n- column: %s\n- session: %s\n- role: %s\n", t.Project, t.Column, t.Session, t.Role)
	fmt.Fprintf(&b, "- 本回合工作区路径: %s\n\n", t.Cwd)

	// ② 第一读链指引。
	b.WriteString("## 二、第一读链（开工第一动作）\n")
	b.WriteString("先读 `.aiteam/onboarding.md`「五、接入指引」节与 `AGENTS.md` aiteam 区块" +
		"（服务地址/五命令/纪律面所在），按其完成本会话接入。\n\n")

	// ③ 消费规则。
	b.WriteString("## 三、消费规则\n")
	b.WriteString("对回合携带的命中消息（{{MESSAGE}} 参数）执行完整消费流程：" +
		"`poll` → 按 level 分级响应 → `ack` → 回执。\n\n")

	// ④ 两句纪律句（R7.2 定稿逐字）。
	b.WriteString("## 四、纪律句\n")
	b.WriteString(DisciplineSentinelLine)
	b.WriteByte('\n')
	b.WriteString(DisciplineNoResidentLine)
	b.WriteString("\n\n")

	// ⑤ 回归红线。
	b.WriteString("## 五、回归红线\n")
	b.WriteString("输出脱敏（密钥/令牌不落产物）；禁 push；禁发布面操作。\n\n")

	// ⑥ 回执契约。
	b.WriteString("## 六、回执契约\n")
	b.WriteString("完成或受阻均 `send --to-role controller` 回执。" +
		"AITEAM_SERVER/AITEAM_TOKEN 环境变量已注入，勿另配 cli.json 或显式 --server 指他址。\n")
	return b.String()
}

// composeMessages 组文可跑子集消息（{{MESSAGE}} 值）：逐消息注记头（seq/kind/
// level/from）+正文，seq 升序、消息间空行分隔；总长超 64KB 截断并置 truncated
// （R4.4：独立标志不入失败分类，成功回合也可截断）。调用方保证入参升序
// （filterByPositions 产出），此处兜底再排。
func composeMessages(msgs []histMessage) (string, bool) {
	sorted := append([]histMessage(nil), msgs...)
	sortBySeq(sorted)
	var b strings.Builder
	for i, m := range sorted {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "[seq=%d kind=%s level=%s from=%s]\n%s", m.Seq, m.Kind, m.Level, m.Sender, m.Body)
	}
	s := b.String()
	if len(s) <= maxMessageBytes {
		return s, false
	}
	return truncateUTF8(s, maxMessageBytes), true
}

// sortBySeq seq 升序排序（组文可读性与批次序稳定面）。
func sortBySeq(msgs []histMessage) {
	for i := 1; i < len(msgs); i++ {
		for j := i; j > 0 && msgs[j].Seq < msgs[j-1].Seq; j-- {
			msgs[j], msgs[j-1] = msgs[j-1], msgs[j]
		}
	}
}

// truncateUTF8 按字节上限截断并回退至 rune 起始（防把多字节字符切碎成非法
// UTF-8——同 truncateDiag 口径）。
func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	n := limit
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
