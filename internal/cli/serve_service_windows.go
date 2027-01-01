//go:build windows

// serve_service_windows.go —— v0.6-M64 W-B T1/T2 serve 原生 Windows 服务化
// （NSSM 包装层退役——serve 一件）+ v0.6.1 T0 日志落点顺带修（P2-11 同病）：
//
//   - T1 运行形态：`aiteam serve --service`——svc.Handler.Execute（骨架/安装面/
//     停机删除/等待服务态/RecoveryAction 段自 v0.6.1 起与 keeper 共享
//     service_common_windows.go——P2-9 双胞胎共享件，差异参数显式回放：缺省名/
//     --config 可空/停机等待 15s/单档 RecoveryAction/泵退出形态——行为逐字节保持）；
//     Stop/Shutdown 分支接 serve.go 既有 shutdown() 语义（Shutdown 等 in-flight
//     收敛+10s 上限强制收敛——排空定义=既有语义，勿重定义）；前台形态缺省逐字节
//     零变化。
//   - T2 安装面：`aiteam serve install-service`/`uninstall-service`——svc/mgr
//     CreateService（失败恢复策略 RecoveryAction 重启延迟 5s/ResetPeriod 86400s）
//     +安装幂等+账户面（--user/--password 透传，缺省 LocalSystem）。
//   - T0（v0.6.1 P2-11）：服务形态日志落部署根（exe 目录）serve-service.log 追加
//     写+10MB 轮转（镜像 keeper 实现）——serve --config 可空三态下落点恒定义；
//     落点不可用→降级 stderr 不阻启动。
//
// 服务名纪律（红线①）：服务形态测试一律 temp 服务名+temp 二进制+temp 库目录
// （如 aiteam-selftest-*），绝不 sc 触碰生产 aiteam/aiteam-keeper 两服务；测毕即卸即清。
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// defaultServiceName 缺省服务名（生产惯例=aiteam；temp 测试必须显式 --name
// aiteam-selftest-* 形态——红线①绝不触碰生产服务名）。
const defaultServiceName = "aiteam"

// svcRecoveryDelay SCM 失败恢复重启延迟（候裁 e：5s——SCM 自动拉起兜底，与 NSSM
// Restart 常用值同量级）；serve 服务日志文件名（v0.6.1 T0：部署根恒定义）。
const (
	svcRecoveryDelay      = 5 * time.Second
	serveSvcLogFileName   = "serve-service.log"
	serveSvcUninstallWait = 15 * time.Second // 停机等待既有值（≥排空上限 10s——零变化）
)

// serveSvcParams 双胞胎差异参数面（P2-9——serve 侧回放值=既有行为逐字节）。
func serveSvcParams() *svcTwinsParams {
	return &svcTwinsParams{
		cmdLabel:       "aiteam serve",
		defaultName:    defaultServiceName,
		configRequired: false, // serve --config 可空（exe 目录探测链）
		uninstallWait:  serveSvcUninstallWait,
		nssmGuard:      false, // 辨 NSSM=keeper 迁移窗口新增面——serve 零变化
	}
}

// serveService svc.Handler 实现（W-B T1）：ctx 由 SCM ChangeRequest 驱动 cancel
// （Stop/Shutdown→既有 shutdown 语义收敛）；ready 回调（Listen 就绪）报 SCM
// START_RUNNING（Accepts=Stop|Shutdown——SCM 可发停机请求）。
type serveService struct {
	args []string // --service 之后剩余 serve 参数（--config 等透传装配链）
}

// Execute svc.Handler 契约实现（骨架=svcExecFrame 共享件，参数回放 serve 先例
// 行为逐字节：run 返回后无条件报 StopPending〔stopPendingAlways——含启动失败，
// P2-1 指出的先例同病保留零变化〕；泵首个 Stop 即退出〔pumpExitsOnStop〕；
// StopPending 只在收尾报〔pumpStopPending=false〕）。返回 (false, exitCode)：
// exitCode 0=优雅停机（进程真退+端口释放+锁释放——W-B T6 优雅 stop 幕断言面）。
func (m *serveService) Execute(_ []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	return svcExecFrame(r, s, svcExecFrameOpts{
		startWaitHint:     15_000,
		stopWaitHint:      uint32(shutdownGracePeriod / time.Millisecond),
		stopPendingAlways: true,
		pumpStopPending:   false,
		pumpExitsOnStop:   true,
	}, func(ctx context.Context, report svcReportFunc) uint32 {
		err := serve(ctx, m.args, func(addr string) {
			report(svc.Running, svc.AcceptStop|svc.AcceptShutdown, 15_000)
			_ = addr // listen 地址不透 SCM（看板/日志面已有）
		})
		if err != nil && !errors.Is(err, errServiceStopped) {
			return 1
		}
		return 0
	})
}

// errServiceStopped 优雅停机语义哨兵（serve ctx.Done 分支返回值经 shutdown 透传，
// 服务路径把「优雅停机完成」与「运行期故障」区分——前者 exit 0 后者 exit 1）。
var errServiceStopped = errors.New("服务已优雅停机")

// runServiceMode --service 分流落点（serve.go 调用；svc.Run 阻塞至 SCM 停机）。
// ctx 参数仅保签名对齐（svc 形态的停机 ctx 由 Execute 自建——SCM 请求面驱动）。
func runServiceMode(_ context.Context, restArgs []string, configPath string) error {
	// v0.6.1 T0（P2-11）：服务形态日志落部署根 serve-service.log（exe 目录——
	// serve --config 可空三态下落点恒定义）追加写+10MB 轮转（镜像 keeper 实现，
	// 候裁 d）；落点不可用→降级 stderr 不阻启动。双写顺序=文件在前 stderr 在后
	// （io.MultiWriter 遇错即停语义——文件是主落点；rotateWriter 包内吸收文件段
	// 错误保 stderr 段）。前台形态不建落点（slog 缺省 stderr 逐字节零变化）。
	root, derr := exeDir()
	if w, lerr := openServiceLog(root, serveSvcLogFileName); lerr != nil {
		lerrOut := lerr
		if derr != nil {
			lerrOut = fmt.Errorf("%v（exe 目录解析: %v）", lerr, derr)
		}
		slog.Warn("serve 服务日志落点不可用——降级 stderr 不阻启动", "dir", root, "err", lerrOut)
	} else {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.MultiWriter(w, os.Stderr), nil)))
	}
	args := restArgs
	if configPath != "" {
		args = append([]string{"--config", configPath}, args...)
	}
	// 服务名：SCM 以服务名拉起进程（Execute args[0]=服务名）；svc.Run 第一参=
	// 本进程登记名（isWindowsService 校验面）——服务名恒 aiteam 惯例（temp 测试
	// 经 install-service --name 落 temp 名+binPath 显式 --service，svc.Run 登记名
	// 缺省名不影响 SCM 侧归属）。交互终端直跑 --service=isWindowsService false
	// →显式报错（防误用：交互面请用前台形态）。
	isSvc, err := svc.IsWindowsService()
	if err != nil {
		return fmt.Errorf("服务形态探测失败: %w", err)
	}
	if !isSvc {
		return fmt.Errorf("--service 须由 Windows 服务控制管理器（SCM）拉起运行——交互终端请用前台形态 aiteam serve（不带 --service）")
	}
	return svc.Run(defaultServiceName, &serveService{args: args})
}

// runServeServiceCmd install-service/uninstall-service 子命令入口（RunServe 分流）。
func runServeServiceCmd(verb string, args []string) error {
	switch verb {
	case "install-service":
		return runServeInstall(args)
	case "uninstall-service":
		return runServeUninstall(args)
	}
	return fmt.Errorf("%w: 未知服务动词 %q", ErrUsage, verb)
}

// serveInstallFlags 安装/卸载共用参数面（共享件别名——P2-9 单源，测试形态兼容面）。
type serveInstallFlags = svcInstallFlags

// parseServeInstallFlags 安装参数面解析（共享件薄壳——缺省名/config 可空差异回放）。
func parseServeInstallFlags(verb string, args []string, f *serveInstallFlags) error {
	parsed, err := parseSvcInstallFlags(serveSvcParams(), verb, args)
	if f != nil {
		*f = parsed
	}
	return err
}

// serviceBinPath 服务可执行命令行固化（exe 绝对路径+serve --service+--config）：
// 跨机拷贝即用判据的落点——binPath 引用本机 exe 绝对路径，重装/移动部署根需重装
// （幂等重装面覆盖）。共享件薄壳（buildSvcBinPath——7045 逐段转义形态单源）。
func serviceBinPath(configPath string) (string, []string, error) {
	return buildSvcBinPath("serve", configPath)
}

// runServeInstall 安装面（W-B T2）：svc/mgr CreateService+RecoveryAction+幂等
// （共享件组装——文案与行为逐字节保持先例）。
func runServeInstall(args []string) error {
	params := serveSvcParams()
	var f serveInstallFlags
	if err := parseServeInstallFlags("install-service", args, &f); err != nil {
		return err
	}
	if f.user == "" && f.password != "" {
		return fmt.Errorf("%w: --password 须与 --user 配套（LocalSystem 无需密码）", ErrUsage)
	}
	cfgAbs, err := resolveSvcConfigPath(&f, params.configRequired)
	if err != nil {
		return err
	}
	exePath, svcArgs, err := serviceBinPath(cfgAbs)
	if err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务控制管理器失败（须管理员权限运行）: %w", err)
	}
	defer m.Disconnect()

	// 幂等面：已装=提示 exit 0；--force=先卸再装（重装）。
	if existing, oerr := m.OpenService(f.name); oerr == nil {
		existing.Close()
		if !f.force {
			fmt.Printf("服务 %s 已安装（重装请加 --force；现有配置不动）\n", f.name)
			return nil
		}
		if err := uninstallServiceByName(m, f.name, params.uninstallWait); err != nil {
			return fmt.Errorf("重装前置卸载失败: %w", err)
		}
	}

	cfg := mgr.Config{
		StartType:    mgr.StartAutomatic,
		DisplayName:  "aiteam serve",
		Description:  "aiteam 多会话通讯总线服务（原生 SCM 形态——NSSM 包装层退役，serve 一件）",
		Dependencies: []string{"Tcpip"},
	}
	if f.user != "" {
		cfg.ServiceStartName = f.user
		cfg.Password = f.password
	}
	// exepath=裸 exe、args 逐段传（mgr 内部逐段 EscapeArg）——注册面与裸 sc
	// create binPath= 同型（7045 双层转义缺陷回归锚见 TestServiceBinPathRegistryForm）。
	s, err := createSvcWithRecovery(m, f.name, exePath, cfg, svcArgs,
		[]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: svcRecoveryDelay}},
		uint32(svcRecoveryResetPeriod))
	if err != nil {
		return err
	}
	defer s.Close()

	// 失败恢复策略（候裁 e）：崩溃/强杀后 SCM 自动重启（延迟 5s，重置期 1 天）
	// ——强杀自愈幕的机制面（进程真死≠服务死：SCM 拉起新进程恢复值守）。
	fmt.Printf("服务 %s 已安装（bin=%s %s；启动: net start %s；停止: net stop %s；卸载: aiteam serve uninstall-service --name %s）\n",
		f.name, exePath, strings.Join(svcArgs, " "), f.name, f.name, f.name)
	return nil
}

// runServeUninstall 卸载面（W-B T2）：标记删除（运行中服务=先 net stop 再卸——
// 提示面）；幂等（未装=提示 exit 0）。
func runServeUninstall(args []string) error {
	params := serveSvcParams()
	var f serveInstallFlags
	if err := parseServeInstallFlags("uninstall-service", args, &f); err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务控制管理器失败（须管理员权限运行）: %w", err)
	}
	defer m.Disconnect()
	if _, oerr := m.OpenService(f.name); oerr != nil {
		fmt.Printf("服务 %s 未安装（幂等卸载零动作）\n", f.name)
		return nil
	}
	if err := uninstallServiceByName(m, f.name, params.uninstallWait); err != nil {
		return err
	}
	fmt.Printf("服务 %s 已卸载（标记删除：运行中实例停止后彻底移除；残留句柄由 SCM 回收）\n", f.name)
	return nil
}
