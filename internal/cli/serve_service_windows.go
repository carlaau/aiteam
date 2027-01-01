//go:build windows

// serve_service_windows.go —— v0.6-M64 W-B T1/T2 serve 原生 Windows 服务化
// （NSSM 包装层退役——serve 一件，keeper 服务化另批候选）：
//
//   - T1 运行形态：`aiteam serve --service`——golang.org/x/sys/windows/svc（go.mod
//     既有 module 内子包，依赖面零新增，候裁 a）实现 svc.Handler.Execute；
//     Stop/Shutdown 分支接 serve.go 既有 shutdown() 语义（Shutdown 等 in-flight
//     收敛+10s 上限强制收敛——排空定义=既有语义，勿重定义）；前台形态缺省逐字节
//     零变化。
//   - T2 安装面：`aiteam serve install-service`/`uninstall-service`——svc/mgr
//     CreateService（失败恢复策略 RecoveryAction 重启延迟 5s/ResetPeriod 86400s，
//     候裁 e）+安装幂等（已装=提示 exit 0 或 --force 重装）+账户面（--user/--password
//     透传 CreateService 起始名，缺省 LocalSystem——NSSM ObjectName 专用账户等价物）。
//
// 服务名纪律（红线①）：服务形态测试一律 temp 服务名+temp 二进制+temp 库目录
// （如 aiteam-selftest-*），绝不 sc 触碰生产 aiteam/aiteam-keeper 两服务；测毕即卸即清。
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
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
// Restart 常用值同量级）；svcRecoveryResetPeriod 计数重置期（86400s=1 天）。
const (
	svcRecoveryDelay       = 5 * time.Second
	svcRecoveryResetPeriod = 86400
)

// serveService svc.Handler 实现（W-B T1）：ctx 由 SCM ChangeRequest 驱动 cancel
// （Stop/Shutdown→既有 shutdown 语义收敛）；ready 回调（Listen 就绪）报 SCM
// START_RUNNING（Accepts=Stop|Shutdown——SCM 可发停机请求）。
type serveService struct {
	args []string // --service 之后剩余 serve 参数（--config 等透传装配链）
}

// Execute svc.Handler 契约实现。返回 (false, exitCode)：exitCode 0=优雅停机
// （进程真退+端口释放+锁释放——W-B T6 优雅 stop 幕断言面）。
func (m *serveService) Execute(_ []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	s <- svc.Status{State: svc.StartPending, WaitHint: 15_000}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for req := range r {
			switch req.Cmd {
			case svc.Stop, svc.Shutdown:
				cancel() // serve 的 ctx.Done 分支→shutdown()（10s 上限排空既有语义）
				return
			case svc.Pause, svc.Continue:
				// 一期不接 Pause/Continue（serve 无可暂停语义——SCM 不发未 Accept 的请求）
			}
		}
	}()
	ready := func(addr string) {
		s <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown, WaitHint: 15_000}
		_ = addr // listen 地址不透 SCM（看板/日志面已有）
	}

	err := serve(ctx, m.args, ready)

	// 收尾：SCM StopPending（停机窗报告——NSSM 2017 停机报告缺失缺陷的根修对照面）。
	s <- svc.Status{State: svc.StopPending, WaitHint: uint32(shutdownGracePeriod / time.Millisecond)}
	if err != nil && !errors.Is(err, errServiceStopped) {
		return false, 1
	}
	return false, 0
}

// errServiceStopped 优雅停机语义哨兵（serve ctx.Done 分支返回值经 shutdown 透传，
// 服务路径把「优雅停机完成」与「运行期故障」区分——前者 exit 0 后者 exit 1）。
var errServiceStopped = errors.New("服务已优雅停机")

// runServiceMode --service 分流落点（serve.go 调用；svc.Run 阻塞至 SCM 停机）。
// ctx 参数仅保签名对齐（svc 形态的停机 ctx 由 Execute 自建——SCM 请求面驱动）。
func runServiceMode(_ context.Context, restArgs []string, configPath string) error {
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

// serveInstallFlags 安装/卸载共用参数面。
type serveInstallFlags struct {
	name     string // 服务名（temp 测试=aiteam-selftest-*，红线①）
	config   string // --config 透传（binPath 固化）
	user     string // 账户面（NSSM ObjectName 专用账户等价物；空=LocalSystem）
	password string
	force    bool // 已装时重装（Delete→重 Create）
}

func parseServeInstallFlags(verb string, args []string, f *serveInstallFlags) error {
	fs := flag.NewFlagSet("aiteam serve "+verb, flag.ContinueOnError)
	fs.StringVar(&f.name, "name", defaultServiceName, "服务名（temp 测试须用 aiteam-selftest-* 形态；绝不触碰生产 aiteam-keeper）")
	fs.StringVar(&f.config, "config", "", "配置文件路径（固化进服务 binPath；空=exe 目录探测链）")
	fs.StringVar(&f.user, "user", "", "服务运行账户（NSSM ObjectName 专用账户等价物；空=LocalSystem）")
	fs.StringVar(&f.password, "password", "", "服务运行账户密码（--user 非空时配套）")
	fs.BoolVar(&f.force, "force", false, "已安装时先卸再装（重装）")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %v", ErrUsage, err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%w: 无法识别的位置参数 %q", ErrUsage, fs.Args())
	}
	return nil
}

// serviceBinPath 服务可执行命令行固化（exe 绝对路径+serve --service+--config）：
// 跨机拷贝即用判据的落点——binPath 引用本机 exe 绝对路径，重装/移动部署根需重装
// （幂等重装面覆盖）。
func serviceBinPath(configPath string) (string, []string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", nil, fmt.Errorf("解析自身可执行文件失败: %w", err)
	}
	args := []string{"serve", "--service"}
	if configPath != "" {
		args = append(args, "--config", configPath)
	}
	return exe, args, nil
}

// runServeInstall 安装面（W-B T2）：svc/mgr CreateService+RecoveryAction+幂等。
func runServeInstall(args []string) error {
	var f serveInstallFlags
	if err := parseServeInstallFlags("install-service", args, &f); err != nil {
		return err
	}
	if f.user == "" && f.password != "" {
		return fmt.Errorf("%w: --password 须与 --user 配套（LocalSystem 无需密码）", ErrUsage)
	}
	exePath, svcArgs, err := serviceBinPath(f.config)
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
		if err := uninstallServiceByName(m, f.name); err != nil {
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
	s, err := m.CreateService(f.name, exePath, cfg, svcArgs...)
	if err != nil {
		return fmt.Errorf("创建服务 %s 失败: %w", f.name, err)
	}
	defer s.Close()

	// 失败恢复策略（候裁 e）：崩溃/强杀后 SCM 自动重启（延迟 5s，重置期 1 天）
	// ——强杀自愈幕的机制面（进程真死≠服务死：SCM 拉起新进程恢复值守）。
	ra := []mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: svcRecoveryDelay}}
	if err := s.SetRecoveryActions(ra, uint32(svcRecoveryResetPeriod)); err != nil {
		return fmt.Errorf("设置失败恢复策略失败: %w", err)
	}
	fmt.Printf("服务 %s 已安装（bin=%s %s；启动: net start %s；停止: net stop %s；卸载: aiteam serve uninstall-service --name %s）\n",
		f.name, exePath, strings.Join(svcArgs, " "), f.name, f.name, f.name)
	return nil
}

// runServeUninstall 卸载面（W-B T2）：标记删除（运行中服务=先 net stop 再卸——
// 提示面）；幂等（未装=提示 exit 0）。
func runServeUninstall(args []string) error {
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
	if err := uninstallServiceByName(m, f.name); err != nil {
		return err
	}
	fmt.Printf("服务 %s 已卸载（标记删除：运行中实例停止后彻底移除；残留句柄由 SCM 回收）\n", f.name)
	return nil
}

// uninstallServiceByName 停机+删除共面（--force 重装与卸载共用）：运行中先发
// Stop 控制并等 STOPPED（停机报告语义齐备——NSSM STOP_PENDING 卡死缺陷的根修
// 对照面），再 Delete 标记删除。
func uninstallServiceByName(m *mgr.Mgr, name string) error {
	s, err := m.OpenService(name)
	if err != nil {
		return nil // 竞态：已不在——幂等零动作
	}
	defer s.Close()
	if st, serr := s.Query(); serr == nil && st.State != svc.Stopped {
		if _, serr := s.Control(svc.Stop); serr == nil {
			waitServiceState(s, svc.Stopped, 15*time.Second)
		}
	}
	if err := s.Delete(); err != nil {
		return fmt.Errorf("删除服务 %s 失败: %w", name, err)
	}
	return nil
}

// waitServiceState 轮询等服务到达目标态（停机窗收敛上限 timeout——到时即返回，
// Delete 对 STOP_PENDING 态服务仍可标记删除，SCM 停机后回收）。
func waitServiceState(s *mgr.Service, want svc.State, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st, err := s.Query()
		if err != nil || st.State == want {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}
