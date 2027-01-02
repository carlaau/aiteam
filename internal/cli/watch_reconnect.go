package cli

// watch_reconnect.go —— M-67 watch 断线自动重连自愈（v0.6.2 批，任务书
// task-m67-watch-reconnect.md §二 T1/T2）：`aiteam watch` 对 serve 断线从
// 「当轮即死+退出码泛化」改造为「重连循环自愈+心跳失联语义退出码 7」。
//
// 错误分类矩阵（改造点=watch.go runWatch poll err 非 ctx 取消非退位态分支）：
//   - client.UnreachableError（连接失败/30s 超时/响应中途断链）→ 进入重连循环；
//   - APIError 5xx（502/503/504 反代重启窗、500 含 SQLite busy 瞬态）→ 归入重连（裁定 P2-1）；
//   - APIError 非 5xx（4xx、3xx 重定向、其余）→ 照旧退 4 不入重连（408/429 瞬态 4xx
//     默认不入，登记）；退位态（404 sentinel_not_found）→ 退 4 禁重试（M-53 防死循环，
//     重连循环内前置判定）；
//   - 其他未知错误 / 2xx 但响应体非 JSON → fail 照旧退 1 不入重连（候裁 c/登记残余）。
//
// 重连循环语义（任务书 T1.1~T1.5 裁定落笔）：
//   - 退避节奏：1s 起倍增封顶 5s，序列写死 1,2,4,5,5…；步长对「剩余自愈窗」与
//     「剩余 maxWait」钳制（servicegate.go 先例形态；cli 包独立实现+差异登记=P3-3）。
//   - 总自愈窗：默认 10 分钟（自首次失败起）。判据：>机器重启量级（1~3 分钟）留余量、
//     <会话失联阈值 900s（config.go）、>keeper 不可达升级阈值（3 tick≈90s）。
//   - 窗内任意 poll 成功 = 重连成功：零语义退出继续侦听；stderr 两行（断线首行+恢复横幅，
//     N=断线时长、M=失败尝试数含首次，定义写死）。
//   - 窗耗尽 → 先落 stderr 文案（exit 7 语义句，含码字面、管辖分叉在前、无 --force）、
//     再尽力 del（2s 超时照旧；发不出=死行在列既有设计）→ exit 7；窗耗尽判定成立后
//     到达的信号以 7 收口（finish 走 WithoutCancel，显式写死——B6/5.3）。
//   - maxWait 并存（候裁 f 写死）：判定次序=ctx→maxWait→重连（poll 返回后先判再进
//     重连，防多进一轮）；到点即退 6 不再发请求；到点时处重连态 → stderr 声明句
//     「到点时断线中，本码不代表窗内无新信」；退避 sleep 对剩余 maxWait 钳制。
//   - 永久性错误（TLS 证书失效/地址改配）落 Unreachable 重试满窗才退 7——代价有界，
//     登记不特判（P3-4）。
//
// env 通道四规则（裁定 b+A4）：
//   ① 取值=Go 时长字面（90s/10m/1h），裸数字非法；
//   ② 非法值（解析失败或 ≤0）按用法错退 2，教学句点名变量名（沿 identity_env.go
//     「损坏即报错不静默降级」先例），不提供 0=关闭的隐式语义；
//   ③ 优先序=env 非空覆盖包级变量，包级变量（缺省 10m）为默认值唯一来源，单测改
//     包级变量须清 env（clearLookupChainEnv 增此一键）；
//   ④ 主机级旋钮：对本机全部 watch 进程生效（AI 窗/hook 补挂/keeper 子哨兵都经
//     环境继承），调大破 900s 判据由运维自担（文档写明）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"aiteam/internal/client"
)

// envWatchHealWindow 自愈窗环境变量名（主机级旋钮，规则见文件头注④）。
const envWatchHealWindow = "AITEAM_WATCH_HEAL_WINDOW"

// watchHealWindow 自愈窗包级变量：默认值唯一来源（10m，判据见文件头注）。
// env 非空覆盖本值（resolveWatchHealWindow）；单测改本值须清 env（A4 规则③）。
var watchHealWindow = 10 * time.Minute

// resolveWatchHealWindow 解析自愈窗生效值：env 非空则覆盖包级变量；非法值
// （解析失败或 ≤0）按用法错退 2（教学句点名变量名，规则②）。注册期不走自愈窗
// （fail-fast 既有语义，P2-5 不采），故本函数只在 runWatchCmd 注册前调用一次。
func resolveWatchHealWindow() (time.Duration, error) {
	v := strings.TrimSpace(os.Getenv(envWatchHealWindow))
	if v == "" {
		return watchHealWindow, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%w: env %s 形态不合法（%q）——须为 Go 时长字面（如 90s/10m/1h），且须大于 0（不提供 0=关闭的隐式语义）",
			ErrUsage, envWatchHealWindow, v)
	}
	return d, nil
}

// pollReconnectable poll 错误分类（矩阵见文件头注）：Unreachable 族（连接失败/
// 30s 超时/响应中途断链）与 APIError 5xx（反代重启窗/500 瞬态）→ 可重连；其余
// （4xx/3xx/未知/2xx 非 JSON→fail 透传、404 退位→退 4 禁重试）不在本函数面。
func pollReconnectable(err error) bool {
	var ue *client.UnreachableError
	if errors.As(err, &ue) {
		return true
	}
	var ae *client.APIError
	if errors.As(err, &ae) && ae.StatusCode >= 500 {
		return true
	}
	return false
}

// watchBackoffBase / watchBackoffMax 退避节奏常量（候裁 a：1s 起倍增封顶 5s，
// 序列写死 1,2,4,5,5…）。cli 包独立实现+差异登记=P3-3（不抽共享 helper——
// servicegate.go / keeper backoff / send 镜像重试等已有先例形态互不共享）。
const (
	watchBackoffBase = 1 * time.Second
	watchBackoffMax  = 5 * time.Second
)

// stderr 重连/退出码文案输出面（生产=os.Stderr；测试=deps 注入 errOut——
// runHitHook 同款 nil 回落惯例）。
func (d watchDeps) stderr() io.Writer {
	if d.errOut != nil {
		return d.errOut
	}
	return os.Stderr
}

// watchExit7Message exit 7 语义句（T2 定稿逐字：码字面在前、管辖分叉在前、
// 无 --force；N=断线总时长、M=失败尝试数含首次，定义写死）。窗耗尽路径
// 先落本文案、再尽力 del——先文案后 del 时序=宿主通知链只传退出码时 stderr
// 已带全部处置指引（任务书 T2 裁定候裁 d）。
func watchExit7Message(elapsed time.Duration, attempts int) string {
	return fmt.Sprintf("exit 7=serve 不可用自愈窗耗尽（%ds/%d 次重试），哨兵已自证退出——已入 keeper 管辖：零动作，keeper 下轮 tick 自动补挂；未管辖坐标：先探活 serve，可达再重挂一次（普通挂；恢复/接手场景照纪律 8、9），不可达勿重挂勿循环\n",
		int(elapsed.Seconds()), attempts)
}

// runWatchReconnect 重连子循环（任务书 T1 重连循环语义；调用点=runWatch poll
// 错误分类后的可重连分支）。从首个可重连错误起（attempts=1 含首次），按
// 1,2,4,5,5… 退避重试，终局四形态：
//   - ctx 取消（信号）→ finish 收尾退 6；
//   - --max-wait 到点（醒后先判再发——到点即退 6 不再发请求）→ stderr 声明句
//     （P2-3「到点时断线中，本码不代表窗内无新信」）→ finish 退 6；
//   - 窗耗尽（now-firstFail ≥ healWindow）→ 先落 exit 7 文案、再 finish 尽力
//     del → 退 7；本分支不判 ctx——窗耗尽判定成立后到达的信号以 7 收口
//     （B6/5.3 显式写死，finish 走 WithoutCancel del 照发）；
//   - 恢复（poll 成功）→ 恢复横幅（N=断线时长、M=失败尝试数含首次）→
//     (0, true) 由调用方继续主循环侦听（零语义退出——stdout 命中输出面零污染）。
//
// 重连后的第一个应答若是 404 sentinel_not_found（带/不带 holder）→ 走退位
// 退 4，不打恢复横幅（B3——serve 已恢复但哨兵行已被死行换代/force 接管）；
// 其余非可重连错误（4xx/3xx/未知/2xx 非 JSON）照旧 fail 透传（矩阵候裁 c/B2）。
// 判定次序恒 ctx→maxWait→窗→poll（候裁 f：醒后先判再发，到点即退不发请求；
// 步长对剩余自愈窗与剩余 maxWait 双钳制——servicegate.go:79-81 先例形态）。
func runWatchReconnect(ctx context.Context, d watchDeps, start time.Time) (int, bool) {
	healWindow := d.healWindow
	if healWindow <= 0 {
		healWindow = watchHealWindow
	}
	firstFail := d.now()
	attempts := 1 // M=失败尝试数含首次
	fmt.Fprintf(d.stderr(), "serve 不可用——重连中（退避 1s→5s，自愈窗 %s）\n", healWindow)
	step := watchBackoffBase
	for {
		// 退避步长双钳制：剩余自愈窗与剩余 maxWait（0=无 maxWait 不钳）。
		if rem := healWindow - d.now().Sub(firstFail); step > rem {
			step = rem
		}
		if d.maxWait > 0 {
			if rem := d.maxWait - d.now().Sub(start); step > rem {
				step = rem
			}
		}
		if step < 0 {
			step = 0 // 时钟回拨/边界防御：不阻断，下一拍判定兜底
		}
		if d.sleep(ctx, step) != nil {
			d.finish(ctx) // ctx 取消（信号）：收尾退 6
			return 6, false
		}
		if ctx.Err() != nil {
			d.finish(ctx)
			return 6, false
		}
		now := d.now()
		if d.maxWait > 0 && now.Sub(start) >= d.maxWait {
			// 到点时处重连态：声明句先行（P2-3——maxWait 非命中保证，断线期
			// 窗内新信存在可能性须声明，防误读为「窗内无新信」）。
			fmt.Fprintln(d.stderr(), "--max-wait 到点时断线中，本码不代表窗内无新信")
			d.finish(ctx)
			return 6, false
		}
		if now.Sub(firstFail) >= healWindow {
			// 窗耗尽：先文案后 del → exit 7（本分支不判 ctx，信号以 7 收口——B6）。
			fmt.Fprint(d.stderr(), watchExit7Message(now.Sub(firstFail), attempts))
			d.finish(ctx)
			return 7, false
		}
		_, err := d.poll(ctx)
		if err == nil {
			// 恢复：零语义退出继续侦听+恢复横幅（B8 中性化措辞）。
			fmt.Fprintf(d.stderr(), "serve 已恢复（断线 %ds，重试 %d 次）\n",
				int(d.now().Sub(firstFail).Seconds()), attempts)
			return 0, true
		}
		if ctx.Err() != nil {
			d.finish(ctx) // 取消期错误=信号面影非网络故障
			return 6, false
		}
		// 退位态前置判定（M-41——重连循环内同款前置，禁重试防死循环）。
		var apiErr *client.APIError
		if errors.As(err, &apiErr) &&
			apiErr.StatusCode == http.StatusNotFound &&
			apiErr.Code == "sentinel_not_found" &&
			apiErr.Holder != nil {
			age := apiErr.Holder.AgeSec
			if age < 0 {
				age = 0
			}
			fmt.Fprintf(d.stderr(), "哨兵已被后续挂载顶替（现持有者=%s，最后 ping %ds 前）——本进程退位，已让位给后继哨兵（force 接管或死行换代）\n",
				apiErr.Holder.Session, age)
			return mapExitCode(apiErr), false
		}
		if pollReconnectable(err) {
			attempts++
			step = min(step*2, watchBackoffMax) // 序列写死 1,2,4,5,5…
			continue
		}
		return fail(err), false // 4xx/3xx/未知/2xx 非 JSON：照旧 fail 不入重连
	}
}
