// keeper.go —— `aiteam keeper` 命令入口（b1-spec R3.1，M-44）：OS 常驻进程
// （同 serve 常驻形态，循 RunXxx 惯例）。启动链（R1.3 快失败逐段拒起）：
//
//	--config 显式路径必填（缺省拒起退 2 用法错——spec R1.1 裁量④：不给缺省隐式
//	落点，NSSM 服务账户 profile 下 `~` 解析不可靠会静默指错位）
//	→ LoadKeeperConfig（文件不存在/解析失败退 2，绝不静默回落缺省路径）
//	→ ValidateConfig（本地校验+db_path 存在性预检，失败退 2+诊断指认字段）
//	→ ValidateAgainstServer（探活+项目栏目实存，失败退 2+聚合诊断）
//	→ keeper 私有单实例进程锁（R3.3：库目录级，双起拒起退 1+持有者诊断——AC7；
//	  同时为 R5.6 前提：单例且无在途环，启动回收仅锁后调用）
//	→ store.Open（登记表读写面；主环消费 MaxEventSeqByCoordinate 等 CRUD）
//	→ keeper 统一日志器（R5.7 脱敏层：命令行含 token 落日志恒掩码形态）
//	→ 启动回收三步序（R5.4：①清扫遗留树 ②running→queued；前提 R5.6=锁已取得）
//	→ 信号面（SIGINT/SIGTERM → ctx 取消 → 主环退出 → 在途回合杀树+queued 迁移
//	  +排空收尾——R5.3/R5.5 树杀与优雅停机语义）
//	→ 主环启动（R3.2 tick+事件双驱动）+Dispatch 唤醒回收续跑消费（R5.4③）。
//
// 日志脱敏纪律（R5.7）：本入口各拒起诊断均不含 token 值（ValidateAgainstServer
// 诊断面与锁诊断均无连接参数原值，主环日志记坐标四参不记命令行原文）。
package cli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"aiteam/internal/keeper"
	"aiteam/internal/store"
)

// RunKeeper `aiteam keeper` 一级命令入口（main.go 挂载；返回进程退出码）。
func RunKeeper(args []string) int {
	fs := newFlagSet("aiteam keeper",
		"用法: aiteam keeper --config <keeper.json 路径>（--config 显式路径必填，不给缺省隐式落点）")
	configPath := fs.String("config", "", "keeper 配置文件路径（必填，显式路径——绝不静默回落缺省路径）")
	if proceed, exit := parseFlags(fs, args); !proceed {
		return exit
	}
	if *configPath == "" {
		fmt.Fprintln(os.Stderr,
			"ERROR: 缺少必填参数 --config <keeper.json 路径>（不给缺省隐式落点——NSSM 服务账户 profile 下隐式路径会静默指错位）")
		return 2
	}
	cfg, err := keeper.LoadKeeperConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 2
	}
	if err := keeper.ValidateConfig(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 2
	}
	if err := keeper.ValidateAgainstServer(cfg, nil); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 2
	}

	// keeper 私有单实例进程锁（R3.3）：粒度=库目录级——E2E keeper 与生产 keeper
	// 同机互斥的边界由不同库目录天然隔离；双起=双挂互顶的进程层复刻，拒起+
	// 持有者诊断（AC7）。运行错退 1（非用法错）。
	release, holder, err := keeper.AcquireKeeperLock(filepath.Dir(cfg.DBPath))
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		if holder != "" {
			fmt.Fprintf(os.Stderr, "现持有者: %s\n", holder)
		}
		return 1
	}
	defer release()

	// 登记表读写面（R2：keeper 经 db_path 直开 serve 库——backup 子命令先例；
	// 库文件存在性预检已在 ValidateConfig 完成，store.Open 静默建空库路径不可达）。
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: 打开库文件失败: %v\n", err)
		return 1
	}
	defer func() { _ = st.Close() }()

	// keeper 统一日志器（R5.7）：全部日志路径（主环/命中链/回收清扫面）经脱敏层
	// ——命令行含 token（watch 契约 `--token` 顶格）落日志恒掩码形态。
	logger := keeper.NewKeeperLogger(os.Stderr, cfg.Token)

	// 启动回收三步序（R5.4；前提 R5.6=上方进程锁已取得——属主单例且无在途环）：
	// ①清扫遗留进程树（核身份后杀整树）②running→queued（中断续跑语义）③回收
	// 毕进巡检环+Dispatch 唤醒续跑消费（下方装配与 hh.Dispatch）。
	if err := keeper.RecoverStartup(cfg, st, logger); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 1
	}

	// 优雅停机信号面（R5.5）：SIGINT/SIGTERM → ctx 取消 → 主环退出 → hh.Shutdown
	// （在途回合杀树+running→queued+排空收尾）→ st.Close（defer）。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	loop, hh := assembleKeeperLoop(cfg, st, ctx, logger)
	hh.Dispatch() // R5.4③：回收 queued 的续跑消费（常规路径由 HandleHit/finish 自唤）
	if err := loop.Run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: keeper 主环异常退出: %v\n", err)
		return 1
	}
	// 优雅停机收尾（R5.5）：在途回合杀树+running→queued+wg 排空——st.Close（defer）
	// 前执行，退出窗竞态收敛（零 database is closed 噪声）。
	hh.Shutdown()
	return 0
}

// assembleKeeperLoop 装配 keeper 主环与命中 spawn 执行链（b1-spec R3.2/R4，T4
// 接线；T5 起日志注入统一脱敏层）：NewHitHandler 构造命中登记分类与队列调度面，
// HandleHit 方法值恰为 HitHandlerFunc 签名注入主环交接点。
//
// 生命周期核（signal/优雅停机 × Dispatch/finish，零冲突）：
//   - handler ctx=主环同一信号 ctx：停机时在途读信 HTTP 即刻中止，executeRun
//     走「行保持 queued」的基础设施中断路径（R5.2 重启续跑语义，不写终态）；
//   - 在途回合等待期停机：hh.Shutdown 杀树+running→queued+wg 排空（R5.5），
//     重启后由 RecoverStartup→Dispatch 消费续跑；st.Close（defer）在 Shutdown
//     之后——退出窗竞态收敛，零「database is closed」日志噪声；
//   - watch 子进程树由主环 ctx.Done 面终止（loop.go spawnWatch 树杀语义）；
//     Windows 侧 Job KILL_ON_JOB_CLOSE 进程退出兜底，Unix 侧残留由下次启动
//     RecoverStartup 清扫兜底（R5.3/R5.4①）。
//
// 返回 hh：装配观测面（测试接线核）+优雅停机在途回合处置持有位（RunKeeper
// 停机序列消费）。logger 为可选注入（变参——T4 三参调用形态兼容面，既有装配
// 接线核测试零改动）：缺席时 nil 注入，NewHitHandler/NewLoop 内部落缺省
// slog.Default()；生产入口恒显式注入脱敏层（R5.7）。
func assembleKeeperLoop(cfg *keeper.KeeperConfig, st *store.Store, ctx context.Context, logger ...*slog.Logger) (*keeper.Loop, *keeper.HitHandler) {
	var lg *slog.Logger
	if len(logger) > 0 {
		lg = logger[0]
	}
	hh := keeper.NewHitHandler(cfg, st, keeper.HandlerOpts{Context: ctx, Logger: lg})
	loop := keeper.NewLoop(cfg, st, keeper.LoopOpts{Handler: hh.HandleHit, OnTick: hh.Dispatch, Logger: lg})
	return loop, hh
}
