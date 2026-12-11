// log.go —— keeper 日志脱敏层（b1-spec R5.7/AC6，M-44，T5）：keeper 全部日志
// 路径（主环/handler/spawn/proc——logger 注入统一经 NewKeeperLogger，见
// cli/keeper.go 装配面）落盘前脱敏——`--token` 参数值、Authorization 头、显式
// 密钥串不落日志。子进程命令行含 token（watch 契约 R3.6 显式 `--token` 顶格、
// 配置模板亦可含），记录时一律掩码形态。
//
// 形态裁量=io.Writer 包装（slog TextHandler 底座写穿）：消息与属性值统一在最终
// 行文本上掩码，任何日志路径零遗漏；正则形态面+构造时显式密钥串字面量兜底双层。
//
// 错误路径核验笔（doRequest 面）：token 走 Authorization 头不进 URL——httpc.Do
// 错误文本含 URL 无 token；服务端回显经 truncateDiag 截断入日志，同样过本层。
// 所以配置模板若把 token 拼进 URL（使用者自担形态），字面量兜底仍拦（secrets
// 注入 cfg.Token）。
package keeper

import (
	"io"
	"log/slog"
	"regexp"
	"strings"
)

var (
	// tokenArgRe `--token` 参数值（分立值/等号值/带引号值）→ 掩码。
	tokenArgRe = regexp.MustCompile(`--token([ =])("[^"]*"|[^\s"]+)`)
	// authzRe Authorization 头（含可选 Bearer 方案，slog 属性/原文两形态）→ 掩码。
	authzRe = regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*(?:bearer\s+)?)("[^"]*"|[^\s"',;]+)`)
)

// redactText 单文本脱敏（R5.7）：--token 参数值/Authorization 头按形态掩码，
// 显式密钥串字面量兜底替换。全量替换（不截断）——调用方截断面（truncateDiag）
// 之后仍可过本层。
func redactText(s string, secrets []string) string {
	s = tokenArgRe.ReplaceAllString(s, "--token$1***")
	s = authzRe.ReplaceAllString(s, "${1}***")
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}

// redactWriter 掩码写穿（slog handler 底座 writer 包装）：每次 Write 视为一行
// 记录整体脱敏后落盘；返回原长度——slog 计数语义不受掩码缩短影响。
type redactWriter struct {
	w       io.Writer
	secrets []string
}

func (x *redactWriter) Write(p []byte) (int, error) {
	if _, err := x.w.Write([]byte(redactText(string(p), x.secrets))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// NewKeeperLogger keeper 统一日志器（R5.7 装配入口）：TextHandler+掩码写穿底座。
// secrets=显式密钥串（cfg.Token 等）——字面量级兜底，正则形态外的泄漏点全数拦截。
// 调用方注入面：LoopOpts.Logger / HandlerOpts.Logger / RecoverStartup(logger)。
func NewKeeperLogger(w io.Writer, secrets ...string) *slog.Logger {
	return slog.New(slog.NewTextHandler(&redactWriter{w: w, secrets: secrets}, nil))
}
