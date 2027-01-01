// servicegate.go —— keeper 服务形态启动闸面（v0.6.1 任务书一 T1/T2，候裁 e）：
//
//   - ValidateServiceFormConfig 服务形态相对路径拒闸（P1-2）：只挂 --service 形态
//     （前台零变化）——SCM 直起的服务进程无工作目录配置位，工作目录恒为系统目录
//     （%WinDir%\System32），NSSM AppDirectory=keeper.json 所在目录的兜底随包装层
//     退役；db_path/targets[].cwd 相对值在原生形态=静默落错位（声明文件写进系统
//     目录、回合以系统目录为工作目录起跑），启动期显式拒起+诊断句点名 System32。
//   - ValidateAgainstServerWithRetry 服务形态启动重试窗（候裁 e 已裁）：窗内只对
//     serve 网络层不可达退避重试（开机启动序——serve 与 keeper 两个自启服务并发
//     起跑，keeper 探活遇连接拒绝时窗内退避等 serve 就绪），超窗判配置错拒起；
//     HTTP 层明确应答（非 2xx）不重试=配置错立即返回。窗值包级变量可注入测试。
//     前台形态零变化：仍走 ValidateAgainstServer 单次语义（config.go 原文，诊断
//     句不动）。
//
// 本文件跨平台纯逻辑（GOOS=linux 编译红线面），不 import 平台面。
package keeper

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"time"
)

// ServiceStartRetryWindow 服务形态启动重试窗（候裁 e：15s——WaitHint=窗+余量 20s
// 由调用面声明；包级变量=测试注入面）。前台形态不消费（零变化红线）。
var ServiceStartRetryWindow = 15 * time.Second

// retryBackoffBase/retryBackoffMax 重试退避步长（指数 1s 起倍增封顶 5s；步长不超
// 剩余窗——窗值小的测试注入自动快速收敛，不真等满窗）。
const (
	retryBackoffBase = time.Second
	retryBackoffMax  = 5 * time.Second
)

// ValidateServiceFormConfig 服务形态相对路径拒闸（P1-2）：db_path 与 targets[].cwd
// 必须绝对路径（服务进程工作目录=System32，相对值静默落错位）。只挂 --service
// 形态——前台链不调用本函数，同值配置前台零变化（回归锚见 servicegate_test.go）。
// 空值不拦（必填性归 ValidateConfig 既有诊断，本闸只管绝对性——诊断不重复计数）。
func ValidateServiceFormConfig(cfg *KeeperConfig) error {
	if cfg == nil {
		return (&diagList{}).errf("配置为空（cfg=nil）")
	}
	d := diagList{}
	if cfg.DBPath != "" && !filepath.IsAbs(cfg.DBPath) {
		d.addf("db_path: 相对路径 %q 拒起——服务进程工作目录=System32，须绝对路径（NSSM AppDirectory 兜底已随包装层退役）", cfg.DBPath)
	}
	for i, t := range cfg.Targets {
		if t.Cwd != "" && !filepath.IsAbs(t.Cwd) {
			d.addf("targets[%d].cwd: 相对路径 %q 拒起——服务进程工作目录=System32，须绝对路径（声明文件会写进系统目录、回合会以系统目录为工作目录起跑）", i, t.Cwd)
		}
	}
	return d.err()
}

// ValidateAgainstServerWithRetry 服务形态启动重试窗（候裁 e）：window 内只对网络
// 层不可达退避重试（validateAgainstServerImpl 的 unreachable 分类——config.go 内
// 实现），超窗返回最后一次不可达诊断（调用面判配置错拒起退 2）。HTTP 层明确应答
// 不重试（配置错类立即返回）。ctx 已取消立即返回（服务停机请求优先于重试窗）。
func ValidateAgainstServerWithRetry(ctx context.Context, cfg *KeeperConfig, httpc *http.Client, window time.Duration) error {
	if window <= 0 {
		window = ServiceStartRetryWindow
	}
	deadline := time.Now().Add(window)
	step := retryBackoffBase
	for {
		unreachable, err := validateAgainstServerImpl(ctx, cfg, httpc)
		if err == nil || !unreachable {
			return err // 成功或 HTTP 层应答类（配置错）：立即返回
		}
		remaining := time.Until(deadline)
		if ctx.Err() != nil || remaining <= 0 {
			return fmt.Errorf("服务端不可达（启动重试窗 %s 耗尽）: %w", window, err)
		}
		if step > retryBackoffMax {
			step = retryBackoffMax
		}
		if step > remaining {
			step = remaining
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(step):
		}
		step *= 2
	}
}
