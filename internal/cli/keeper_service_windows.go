//go:build windows

// keeper_service_windows.go —— v0.6.1 任务书一 T1/T2：keeper 原生 Windows 服务化
// （NSSM 包装层退役第二件——退役完整性原则：NSSM 替 keeper 做的事逐项有人接：
// 拉起=svc.Run 本链；日志落点=T0 keeper-service.log；工作目录兜底=服务形态相对
// 路径拒闸（ValidateServiceFormConfig）；退出码策略=svc 专用码映射（候裁 f）；
// 卸载提醒=uninstall --config managed 残留清单（P2-5））。
//
//   - T1 运行形态：`aiteam keeper --service`——svc.Run 先于启动链（P2-7：Load/
//     Validate/ValidateAgainstServer 全在 Execute 内，SCM 连接窗约束）；Stop 请求
//     即报 StopPending（WaitHint=排空上限 15s，候裁 a）→既有优雅停机链（handler
//     Shutdown 排空）+watch 树收（loop wg 同步面）→Stopped 退 0；退出码映射
//     （候裁 f）：优雅停机 0/启动拒起（配置错）2/运行错 1；启动失败路径不报
//     StopPending（状态机跳跃防线）；交互终端直跑显式报错退 1（serve 先例）；
//     请求泵 Stop 后不退出（P3-14）。
//   - T2 安装面：`aiteam keeper install-service --name <必填无缺省> --config <必填
//     绝对化+存在校验>`+RecoveryAction 递增 5s/1min/5min（P2-10）+ResetPeriod
//     86400s+幂等辨 NSSM（ImagePath 判，P2-4）+DisplayName 带服务名后缀防撞名；
//     uninstall 辨 NSSM 拒绝+运行中自动优雅停机（候裁 b 告知句）+可选 --config
//     打印 managed 残留清单（P2-5）。
//
// 服务名纪律（红线①）：服务形态测试一律 temp 服务名 aiteam-selftest-keeper-*
// 前缀+temp 二进制 aiteam-selftest-keeper.exe+temp keeper.json（三绑定）+temp
// 独立工作区，绝不触碰生产 aiteam-keeper 服务与生产 keeper-managed.json；测毕即卸即清。
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"aiteam/internal/keeper"
)

// keeperSvcLogFileName 服务日志文件名（T0）：落 keeper.json 同目录（--config 绝对
// 路径派生，零新 flag——与 NSSM 时代同目录同名=运维册排障路径零变化）。
const keeperSvcLogFileName = "keeper-service.log"

// keeper 服务 SCM 窗声明（候裁 a/e）：
//   - Start WaitHint=启动重试窗 15s+余量 20s（窗内只对 serve 网络不可达退避重试，
//     候裁 e 开机启动序）；
//   - 排空上限=15s（回合树杀宽限 2s+busy_timeout 5s 不叠加+wg watch 树收计入=
//     串行最坏约 9s<15s）——Stop/Shutdown 即报 StopPending 的 WaitHint 载体；
//   - uninstall 等待=排空上限+余量 20s（候裁 a，复审⑥修正「上限+余量」）。
const (
	keeperSvcStartWaitHint = 20 * time.Second
	keeperSvcDrainLimit    = 15 * time.Second
	keeperSvcStopWaitHint  = keeperSvcDrainLimit
	keeperSvcUninstallWait = 20 * time.Second
)

// keeperSvcRunName svc.Run 进程登记名（isWindowsService 校验面；SCM 以服务名拉起
// 进程，temp 测试经 install-service --name 落 temp 名+binPath 显式 --service——
// 本登记名缺省值不影响 SCM 侧归属，serve 先例同形）。
const keeperSvcRunName = "aiteam-keeper"

// keeperSvcRecoveryActions 失败恢复递增延迟数组（P2-10，NSSM 指数节流等价）：
// 首失败档 5s（幕三强杀自愈断言窗）→1min→5min；ResetPeriod 86400s。
var keeperSvcRecoveryActions = []mgr.RecoveryAction{
	{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
	{Type: mgr.ServiceRestart, Delay: time.Minute},
	{Type: mgr.ServiceRestart, Delay: 5 * time.Minute},
}

// keeperSvcParams 双胞胎差异参数面（P2-9——与 serve 差异全在此显式声明）。
func keeperSvcParams() *svcTwinsParams {
	return &svcTwinsParams{
		cmdLabel:       "aiteam keeper",
		defaultName:    "", // --name 必填无缺省（缺省名=生产名，迁移窗口漏传即触生产）
		configRequired: true,
		uninstallWait:  keeperSvcUninstallWait,
		nssmGuard:      true,
	}
}

// keeperService svc.Handler 实现（T1）：ctx 由 SCM ChangeRequest 驱动 cancel；
// report Running（Accepts=Stop|Shutdown）在启动链全过+主环就绪时上报。
type keeperService struct {
	args []string // RunKeeper 透传参数（含 --service——runCore 内解析 --config）

	logClose func() // 服务日志写柄收尾（runCore 建落点后挂上——Execute 返回路径关）
}

// Execute svc.Handler 契约实现。返回 (false, exitCode)：exitCode=svc 专用码
// （候裁 f）——优雅停机 0/启动拒起（配置错）2/运行错 1（runKeeperCore 返回值即
// 退出码，映射零翻译透传）。
func (m *keeperService) Execute(_ []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	defer func() { // 服务日志写柄收尾（svc.Run 返回前进程将退——句柄显式关不赖系统回收）
		if m.logClose != nil {
			m.logClose()
		}
	}()
	return svcExecFrame(r, s, svcExecFrameOpts{
		startWaitHint:     uint32(keeperSvcStartWaitHint / time.Millisecond),
		stopWaitHint:      uint32(keeperSvcStopWaitHint / time.Millisecond),
		stopPendingAlways: false, // 启动失败路径不报 StopPending（P2-1 状态机跳跃防线）
		pumpStopPending:   true,  // Stop 请求即报 StopPending（候裁 a「即报序」）
		pumpExitsOnStop:   false, // 请求泵 Stop 后不退出（P3-14：cancel 后继续排空丢弃）
	}, func(ctx context.Context, report svcReportFunc) uint32 {
		return m.runCore(ctx, report)
	})
}

// runCore 服务形态启动链+主环+排空（svc.Run 先于本链——SCM 连接窗约束 P2-7）：
// --config 解析→T0 日志落点（keeper.json 同目录追加写；落点先于启动链建立——
// 启动诊断全批进同一落点；不可用→降级 stderr 不阻启动）→runKeeperCore（服务形态
// 开关经 --service flag：相对路径拒闸+重试窗+slog 缺省面双写纳管）→退出码透传。
func (m *keeperService) runCore(ctx context.Context, report svcReportFunc) uint32 {
	diag := io.Writer(os.Stderr)
	fs := newFlagSet("aiteam keeper",
		"用法: aiteam keeper --service --config <keeper.json 绝对路径>（--config 显式路径必填）")
	configPath := fs.String("config", "", "keeper 配置文件路径（必填，显式路径）")
	fs.Bool("service", false, "服务运行形态标记（runKeeperCore 共链解析兼容）")
	if proceed, exit := parseFlags(fs, m.args); !proceed {
		return uint32(exit)
	}
	if *configPath == "" {
		fmt.Fprintln(diag, "ERROR: 缺少必填参数 --config <keeper.json 路径>（不给缺省隐式落点）")
		return 2
	}
	// 落点派生：--config 绝对路径同目录（Abs 失败回落原值不阻启动——尽力面）。
	cfgAbs := *configPath
	if abs, aerr := filepath.Abs(cfgAbs); aerr == nil {
		cfgAbs = abs
	}
	// T0：落点先于启动链建立（P1-1 修订项 2——拒起诊断那一批 stderr 直写进同一
	// 落点）；双写顺序=文件在前 stderr 在后（io.MultiWriter 遇错即停语义——文件
	// 是主落点；rotateWriter 包内吸收文件段错误保 stderr 段）。
	if w, lerr := openServiceLog(filepath.Dir(cfgAbs), keeperSvcLogFileName); lerr != nil {
		fmt.Fprintf(diag, "WARN: 服务日志落点不可用（%s 同目录 %s：%v）——降级 stderr 不阻启动\n",
			cfgAbs, keeperSvcLogFileName, lerr)
	} else {
		diag = io.Writer(io.MultiWriter(w, os.Stderr))
		m.logClose = w.Close
	}
	// Running 上报点=启动链全过+主环就绪（runKeeperCore onReady 钩子——Accepts=
	// Stop|Shutdown，SCM 可发停机请求；WaitHint 承接停机排空窗）。
	exit := runKeeperCore(ctx, []string{"--config", cfgAbs}, diag,
		keeper.ServiceStartRetryWindow,
		func() {
			report(svc.Running, svc.AcceptStop|svc.AcceptShutdown, uint32(keeperSvcStopWaitHint/time.Millisecond))
		})
	return uint32(exit)
}

// runKeeperServiceMode --service 分流落点（RunKeeper 调用；svc.Run 阻塞至 SCM
// 停机）。交互终端直跑 --service=isWindowsService false→显式报错退 1（serve 先例
// ——防误用：交互面请用前台形态）。
func runKeeperServiceMode(args []string) int {
	isSvc, err := svc.IsWindowsService()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: 服务形态探测失败: %v\n", err)
		return 1
	}
	if !isSvc {
		fmt.Fprintf(os.Stderr, "ERROR: --service 须由 Windows 服务控制管理器（SCM）拉起运行——交互终端请用前台形态 aiteam keeper（不带 --service）\n")
		return 1
	}
	if err := svc.Run(keeperSvcRunName, &keeperService{args: args}); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: keeper 服务运行失败: %v\n", err)
		return 1
	}
	return 0
}

// runKeeperServiceCmd install-service/uninstall-service 子命令入口（RunKeeper
// 分流）：退出码映射（§4.7）——用法错 2/运行面错误 1/成功 0。
func runKeeperServiceCmd(verb string, args []string) int {
	var err error
	switch verb {
	case "install-service":
		err = runKeeperInstall(args)
	case "uninstall-service":
		err = runKeeperUninstall(args)
	default:
		err = fmt.Errorf("%w: 未知服务动词 %q", ErrUsage, verb)
	}
	if err == nil {
		return 0
	}
	fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
	if errors.Is(err, ErrUsage) {
		return 2
	}
	return 1
}

// runKeeperInstall 安装面（T2）：svc/mgr CreateService+RecoveryAction 递增数组+
// 幂等辨 NSSM+账户面+--name/--config 必填绝对化+成功句回显固化命令行与日志落点。
func runKeeperInstall(args []string) error {
	params := keeperSvcParams()
	f, err := parseSvcInstallFlags(params, "install-service", args)
	if err != nil {
		return err
	}
	if f.user == "" && f.password != "" {
		return fmt.Errorf("%w: --password 须与 --user 配套（LocalSystem 无需密码）", ErrUsage)
	}
	cfgAbs, err := resolveSvcConfigPath(&f, params.configRequired)
	if err != nil {
		return err
	}
	exePath, svcArgs, err := buildSvcBinPath("keeper", cfgAbs)
	if err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务控制管理器失败（须管理员权限运行）: %w", err)
	}
	defer m.Disconnect()

	// 幂等面+辨 NSSM（P2-4）：OpenService 成功先核 ImagePath——非本 exe+--service
	// 形态=现由 NSSM 托管：明示迁移三步拒绝执行（含 --force——生产迁移禁 --force
	// 捷径，M-48 ② STOP_PENDING 撞车在案）。
	if existing, oerr := m.OpenService(f.name); oerr == nil {
		ip, qerr := serviceImagePath(existing)
		existing.Close()
		if qerr == nil && params.nssmGuard && !isNativeServiceForm(ip, exePath) {
			return fmt.Errorf("服务 %s 现由 NSSM 托管（ImagePath 非本 exe+--service 原生形态）——本命令拒绝执行；按迁移三步：①停旧服务（net stop %s）②移除 NSSM 注册（nssm remove %s confirm）③重跑本命令安装。生产迁移禁 --force 捷径（M-48 ② STOP_PENDING 撞车在案）",
				f.name, f.name, f.name)
		}
		if !f.force {
			fmt.Printf("服务 %s 已安装（原生形态；重装请加 --force；现有配置不动）\n", f.name)
			return nil
		}
		if err := uninstallServiceByName(m, f.name, params.uninstallWait); err != nil {
			return fmt.Errorf("重装前置卸载失败: %w", err)
		}
	}

	cfgMgr := mgr.Config{
		StartType:    mgr.StartAutomatic,
		DisplayName:  "aiteam keeper " + f.name, // 带服务名后缀防撞名（P2-4：1078 显示名占用）
		Description:  "aiteam 无人值守执行端 keeper 服务（原生 SCM 形态——NSSM 包装层退役，keeper 一件）",
		Dependencies: []string{"Tcpip"},
	}
	if f.user != "" {
		cfgMgr.ServiceStartName = f.user
		cfgMgr.Password = f.password
	}
	s, err := createSvcWithRecovery(m, f.name, exePath, cfgMgr, svcArgs,
		keeperSvcRecoveryActions, uint32(svcRecoveryResetPeriod))
	if err != nil {
		return err
	}
	defer s.Close()
	// 成功句回显固化命令行与日志落点（P1-1 修订项——安装面即回排障入口）。
	logPath := filepath.Join(filepath.Dir(cfgAbs), keeperSvcLogFileName)
	fmt.Printf("服务 %s 已安装（bin=%s %s；日志: %s；启动: net start %s；停止: net stop %s；卸载: aiteam keeper uninstall-service --name %s）\n",
		f.name, exePath, strings.Join(svcArgs, " "), logPath, f.name, f.name, f.name)
	return nil
}

// runKeeperUninstall 卸载面（T2）：辨 NSSM 拒绝（迁移窗口裸跑不得触碰生产 NSSM
// 服务）+运行中自动优雅停机（候裁 b：停机前告知句——在途回合迁 queued、代挂哨兵
// 全部终止）+标记删除+可选 --config 打印 managed 残留清单（P2-5，ps1 -ConfigPath
// 能力接手）。
func runKeeperUninstall(args []string) error {
	params := keeperSvcParams()
	f, err := parseSvcInstallFlags(params, "uninstall-service", args)
	if err != nil {
		return err
	}
	exePath, _, err := buildSvcBinPath("keeper", "")
	if err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务控制管理器失败（须管理员权限运行）: %w", err)
	}
	defer m.Disconnect()
	s, oerr := m.OpenService(f.name)
	if oerr != nil {
		fmt.Printf("服务 %s 未安装（幂等卸载零动作）\n", f.name)
		return nil
	}
	// 辨 NSSM（P2-4）：目标 ImagePath 非本 exe+--service 形态=拒绝执行。
	ip, qerr := serviceImagePath(s)
	if qerr == nil && !isNativeServiceForm(ip, exePath) {
		s.Close()
		return fmt.Errorf("服务 %s 现由 NSSM 托管（ImagePath 非本 exe+--service 原生形态）——拒绝执行（迁移窗口裸跑不得触碰生产 NSSM 服务）；按迁移三步：①停旧服务（net stop %s）②移除 NSSM 注册（nssm remove %s confirm）③aiteam keeper install-service --name %s --config <keeper.json 绝对路径>",
			f.name, f.name, f.name, f.name)
	}
	// 候裁 b：自动优雅停机+停机前告知句（非交互 CLI 无提示位——显式告知后果）。
	if st, qerr := s.Query(); qerr == nil && st.State != svc.Stopped {
		fmt.Printf("停止服务 %s：在途回合将迁移 queued、代挂哨兵全部终止（服务停机=硬终止代挂哨兵、不发注销——哨兵行按残值窗 15s 失活成死行，属既有设计）\n", f.name)
	}
	s.Close()
	if err := uninstallServiceByName(m, f.name, params.uninstallWait); err != nil {
		return err
	}
	fmt.Printf("服务 %s 已卸载（标记删除：运行中实例停止后彻底移除；残留句柄由 SCM 回收）\n", f.name)
	if f.config != "" {
		return printManagedList(f.config)
	}
	fmt.Println("提示: 各工作区可能残留 .aiteam/keeper-managed.json 声明文件（AI 窗按判定表会读成已管辖）——加 --config <keeper.json 绝对路径> 可打印逐坐标提醒清单")
	return nil
}

// printManagedList managed 残留清单（P2-5，uninstall.ps1 -ConfigPath 能力接手）：
// 照其形态逐坐标打印 cwd/.aiteam/keeper-managed.json 提醒路径——只打印不删除
// （残留会让 AI 窗按判定表误读「已管辖→零哨兵动作」而坐标失守，删除须人工核对）。
func printManagedList(configPath string) error {
	abs := configPath
	if a, aerr := filepath.Abs(configPath); aerr == nil {
		abs = a
	}
	if _, serr := os.Stat(abs); serr != nil {
		return fmt.Errorf("%w: --config keeper.json 不存在: %s（%v）", ErrUsage, abs, serr)
	}
	cfg, err := keeper.LoadKeeperConfig(abs)
	if err != nil {
		return fmt.Errorf("--config keeper.json 解析失败: %v", err)
	}
	fmt.Println("[提醒清单] .aiteam/keeper-managed.json 声明文件（只打印不删除——卸载/移出清单后残留会令 AI 窗按判定表误读已管辖）:")
	listed := 0
	for i, t := range cfg.Targets {
		if t.Cwd == "" {
			fmt.Printf("  targets[%d] cwd 为空，跳过（project=%s column=%s session=%s role=%s）\n",
				i, t.Project, t.Column, t.Session, t.Role)
			continue
		}
		fmt.Printf("  targets[%d] %s（project=%s column=%s session=%s role=%s）\n",
			i, filepath.Join(t.Cwd, ".aiteam", keeper.KeeperManagedFile), t.Project, t.Column, t.Session, t.Role)
		listed++
	}
	if listed == 0 {
		fmt.Println("  keeper.json 无有效坐标（targets 空或全缺 cwd），无声明文件清单")
	} else {
		fmt.Printf("  共 %d 处——存在者须人工核对删除（本命令不自动删除）\n", listed)
	}
	return nil
}
