//go:build windows

// service_common_windows.go —— serve/keeper 服务化双胞胎共享件（v0.6.1 任务书一
// P2-9，base.md §3.4「公共逻辑先抽共享文件，行为差异显式参数化，禁止隐式分叉」）：
//
//   - svcExecFrame Execute 共享骨架：StartPending→请求泵→主链回调（report 状态
//     上报）→StopPending 收尾——启动失败是否报 StopPending（状态机跳跃防线，
//     P2-1）与 Stop 到达即报（候裁 a「StopPending 即报序」）参数化；
//   - svcControlPump 请求泵：Stop/Shutdown→回调+cancel；Stop 后是否退出参数化
//     （serve 先例=退出保持零变化；keeper=不退出继续排空丢弃，P3-14）；
//   - parseSvcInstallFlags 安装参数面（--name/--config/--user/--password/--force
//     五 flag 单源；缺省服务名与 --config 必填性参数化——keeper --name 无缺省，
//     缺省名=生产名迁移窗口漏传即触生产，--config 必填无探测链）；
//   - resolveSvcConfigPath --config 必填+filepath.Abs 绝对化+存在性校验（P1-2，
//     install.ps1:101-117 Resolve-Path 纪律等价）；
//   - buildSvcBinPath 服务可执行命令行固化（exe 绝对路径+子命令+--service+--config
//     逐段形态——mgr 逐段 EscapeArg 同型，7045 双层转义缺陷回归锚两面对拍）；
//   - serviceImagePath/isNativeServiceForm 幂等辨 NSSM 判别面（P2-4：ImagePath
//     含本 exe+--service=原生形态；否则=NSSM 包装服务）；
//   - createSvcWithRecovery CreateService+RecoveryAction 段（递增数组参数化——
//     serve 单档 5s 既有零变化；keeper 递增 5s/1min/5min P2-10）；
//   - uninstallServiceByName/waitServiceState 停机+删除共面（停机等待参数化——
//     serve 15s 既有；keeper=排空上限+余量 20s，候裁 a）；
//   - openServiceLog/rotateWriter 服务日志落点（T0/P1-1：追加写+10MB 大小阈值
//     简单轮转（候裁 d，NSSM AppRotateBytes 同量级）；文件段错误包内吸收——
//     io.MultiWriter 遇错即停语义下文件是主落点但错误不阻断 stderr 段）。
//
// 差异总账（显式参数面，禁隐式分叉）：子命令名（verb）/--config 必填性/缺省名/
// 显示名/日志名/停机等待/RecoveryAction 数组/NSSM 闸——serve 侧行为经参数回放
// 逐字节保持（红线 5：serve 面除 T0 日志落点外零变化）。
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// ─────────────────────────────────────────────────────────────────────────────
// Execute 共享骨架与请求泵
// ─────────────────────────────────────────────────────────────────────────────

// svcExecFrameOpts Execute 骨架差异参数（两镜像逐项显式声明——禁隐式分叉）。
type svcExecFrameOpts struct {
	startWaitHint uint32 // StartPending WaitHint（ms）
	stopWaitHint  uint32 // StopPending WaitHint（ms）——排空上限声明
	// stopPendingAlways=true=主链返回后无条件报 StopPending（serve 先例形态——含
	// 启动失败，P2-1 指出的同病保留零变化）；false=仅主链报过 Running 才报
	// （keeper：启动失败路径不报 StopPending=状态机跳跃防线）。
	stopPendingAlways bool
	// pumpStopPending=true=Stop/Shutdown 到达即报 StopPending（候裁 a「即报序」
	// ——M-48 ② 停机报告语义真对照面）；false=serve 先例（run 返回后报）。
	pumpStopPending bool
	// pumpExitsOnStop=true=请求泵首个 Stop 即 return（serve 先例零变化）；
	// false=cancel 后继续排空丢弃后续控制请求（keeper，P3-14——Interrogate/
	// 关机期 Shutdown 无人消费致分发器卡「待投递」态的根修）。
	pumpExitsOnStop bool
}

// svcReportFunc 状态上报回调（run 主链经此报 Running——骨架记账 runningReported
// 收尾防线判定面）。
type svcReportFunc func(state svc.State, accepts svc.Accepted, waitHint uint32)

// svcExecFrame Execute 共享骨架：StartPending→请求泵→run 回调→StopPending 收尾
// →(false, code)（svc 包在 Execute 返回后报 STOPPED with exitCode——专用码经第二
// 返回值透传，svcSpecificEC=true 形态避免 Win32 错误码误文案，候裁 f）。
func svcExecFrame(r <-chan svc.ChangeRequest, s chan<- svc.Status, opts svcExecFrameOpts,
	run func(ctx context.Context, report svcReportFunc) uint32) (bool, uint32) {

	s <- svc.Status{State: svc.StartPending, WaitHint: opts.startWaitHint}

	ctx, cancel := context.WithCancel(context.Background())
	runningReported := false
	report := func(state svc.State, accepts svc.Accepted, waitHint uint32) {
		if state == svc.Running {
			runningReported = true
		}
		s <- svc.Status{State: state, Accepts: accepts, WaitHint: waitHint}
	}
	stopReport := func() {
		s <- svc.Status{State: svc.StopPending, WaitHint: opts.stopWaitHint}
	}
	go svcControlPump(r, cancel, func() {
		if opts.pumpStopPending {
			stopReport()
		}
	}, opts.pumpExitsOnStop)

	code := run(ctx, report)

	// 收尾 StopPending：serve 形态无条件（先例逐字节）；keeper 形态仅已 Running
	// 才报（启动失败路径不报 StopPending——P2-1 状态机跳跃防线）。
	if runningReported || opts.stopPendingAlways {
		stopReport()
	}
	return false, code
}

// svcControlPump 控制请求泵：Stop/Shutdown→onStop 回调（即报 StopPending 位）+
// cancel；Pause/Continue/Interrogate 一期不接（SCM 不发未 Accept 的请求）。
// exitOnStop=true=首个停机请求即退出（serve 先例）；false=继续 range 排空丢弃
// （keeper——P3-14：x/sys 控制回调向通道同步发送，泵退出后到达的请求致分发器
// 卡「待投递」态，发起方挂到进程退出）。
func svcControlPump(r <-chan svc.ChangeRequest, cancel context.CancelFunc, onStop func(), exitOnStop bool) {
	for req := range r {
		switch req.Cmd {
		case svc.Stop, svc.Shutdown:
			if onStop != nil {
				onStop()
			}
			cancel()
			if exitOnStop {
				return
			}
		case svc.Pause, svc.Continue, svc.Interrogate:
			// 一期不接（keeper 无可暂停语义；Interrogate 忽略由 SCM 侧态面自持）
		}
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 安装参数面（P2-9）
// ─────────────────────────────────────────────────────────────────────────────

// svcTwinsParams 安装/卸载双胞胎差异参数面。
type svcTwinsParams struct {
	cmdLabel       string        // 用法行前缀（"aiteam serve"/"aiteam keeper"）
	defaultName    string        // 缺省服务名；空=--name 必填无缺省（keeper——缺省名=生产名，迁移窗口漏传即触生产）
	configRequired bool          // --config 必填（keeper=true：无 serve 的 exe 目录探测链；serve=false）
	uninstallWait  time.Duration // 停机+删除共面等待：serve=15s 既有；keeper=排空上限+余量 20s（候裁 a）
	nssmGuard      bool          // 幂等/卸载辨 NSSM（keeper=true 迁移窗口；serve=false 零变化）
}

// svcInstallFlags 安装/卸载共用参数面（serveInstallFlags 的共享版）。
type svcInstallFlags struct {
	name     string // 服务名（temp 测试=aiteam-selftest-*，红线①）
	config   string // --config 透传（binPath 固化；keeper uninstall 可选=managed 残留清单）
	user     string // 账户面（NSSM ObjectName 专用账户等价物；空=LocalSystem）
	password string
	force    bool // 已装时重装（Delete→重 Create）
}

// parseSvcInstallFlags 安装参数面单源解析。
func parseSvcInstallFlags(p *svcTwinsParams, verb string, args []string) (svcInstallFlags, error) {
	var f svcInstallFlags
	fs := flag.NewFlagSet(p.cmdLabel+" "+verb, flag.ContinueOnError)
	nameUsage := "服务名（temp 测试须用 aiteam-selftest-* 形态；绝不触碰生产服务名）"
	if p.defaultName == "" {
		nameUsage = "服务名（必填无缺省——缺省名=生产名，迁移窗口漏传即触生产；temp 测试须用 aiteam-selftest-keeper-* 前缀形态）"
	}
	fs.StringVar(&f.name, "name", p.defaultName, nameUsage)
	fs.StringVar(&f.config, "config", "", "配置文件路径（固化进服务 binPath；uninstall 面可选=managed 声明文件残留清单）")
	fs.StringVar(&f.user, "user", "", "服务运行账户（NSSM ObjectName 专用账户等价物；空=LocalSystem）")
	fs.StringVar(&f.password, "password", "", "服务运行账户密码（--user 非空时配套）")
	fs.BoolVar(&f.force, "force", false, "已安装时先卸再装（重装）")
	if err := fs.Parse(args); err != nil {
		return f, fmt.Errorf("%w: %v", ErrUsage, err)
	}
	if fs.NArg() > 0 {
		return f, fmt.Errorf("%w: 无法识别的位置参数 %q", ErrUsage, fs.Args())
	}
	if f.name == "" {
		return f, fmt.Errorf("%w: 缺少必填参数 --name <服务名>（无缺省——缺省名=生产名，迁移窗口漏传即触生产）", ErrUsage)
	}
	return f, nil
}

// resolveSvcConfigPath --config 解析面（P1-2）：configRequired=true 时空值拒起；
// 非空一律 filepath.Abs 绝对化+存在性校验（install.ps1:101-117 Resolve-Path 纪律
// 等价——相对值原样固化进 binPath 会落服务进程工作目录=System32 找不到，交互
// 终端手跑却正常的排障误导形态在此根治）。
func resolveSvcConfigPath(f *svcInstallFlags, configRequired bool) (string, error) {
	if f.config == "" {
		if configRequired {
			return "", fmt.Errorf("%w: 缺少必填参数 --config <配置文件路径>（服务 binPath 固化绝对路径——相对值落服务工作目录 System32 找不到）", ErrUsage)
		}
		return "", nil
	}
	abs, err := filepath.Abs(f.config)
	if err != nil {
		return "", fmt.Errorf("%w: --config 绝对化失败: %v", ErrUsage, err)
	}
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("%w: 配置文件不存在: %s（%v）", ErrUsage, abs, err)
	}
	return abs, nil
}

// buildSvcBinPath 服务可执行命令行固化（exe 绝对路径+verb 子命令+--service+
// --config）：mgr.CreateService exepath=裸 exe、args 逐段传（内部逐段 EscapeArg）
// ——注册面与裸 sc create binPath= 同型（7045 双层转义缺陷回归锚见
// TestServiceBinPathRegistryForm 两面对拍）。
func buildSvcBinPath(verb string, configPath string) (string, []string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", nil, fmt.Errorf("解析自身可执行文件失败: %w", err)
	}
	args := []string{verb, "--service"}
	if configPath != "" {
		args = append(args, "--config", configPath)
	}
	return exe, args, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// 幂等辨 NSSM（P2-4）与 CreateService+RecoveryAction 段
// ─────────────────────────────────────────────────────────────────────────────

// serviceImagePath 读服务 ImagePath（注册面命令行全文——Query Config.BinaryPathName）。
func serviceImagePath(s *mgr.Service) (string, error) {
	cfg, err := s.Config()
	if err != nil {
		return "", err
	}
	return cfg.BinaryPathName, nil
}

// isNativeServiceForm ImagePath 判 aiteam 原生 --service 形态：含本 exe 路径且带
// --service 参数=原生；否则=NSSM 包装服务（ImagePath 指向 nssm.exe、参数为裸服务
// 名形态——判别可靠面）。大小写不敏感（注册表路径形态与盘符大小写漂移容忍）。
func isNativeServiceForm(imagePath, exePath string) bool {
	low, exeLow := strings.ToLower(imagePath), strings.ToLower(exePath)
	return strings.Contains(low, exeLow) && strings.Contains(low, "--service")
}

// svcRecoveryResetPeriod RecoveryAction 计数重置期（86400s=1 天）。
const svcRecoveryResetPeriod = 86400

// createSvcWithRecovery CreateService+失败恢复策略段（RecoveryAction 参数化——
// serve 单档 5s 既有零变化；keeper 递增 5s/1min/5min=P2-10 NSSM 指数节流等价）。
func createSvcWithRecovery(m *mgr.Mgr, name, exePath string, cfg mgr.Config, svcArgs []string,
	recovery []mgr.RecoveryAction, resetPeriod uint32) (*mgr.Service, error) {
	s, err := m.CreateService(name, exePath, cfg, svcArgs...)
	if err != nil {
		return nil, fmt.Errorf("创建服务 %s 失败: %w", name, err)
	}
	if err := s.SetRecoveryActions(recovery, resetPeriod); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("设置失败恢复策略失败: %w", err)
	}
	return s, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// 停机+删除共面与等待服务态
// ─────────────────────────────────────────────────────────────────────────────

// uninstallServiceByName 停机+删除共面（--force 重装与卸载共用）：运行中先发
// Stop 控制并等 STOPPED（停机报告语义齐备——NSSM STOP_PENDING 卡死缺陷的根修
// 对照面），再 Delete 标记删除。waitTimeout=停机等待上限（serve=15s 既有；
// keeper=排空上限+余量 20s，候裁 a——不小于排空上限，否则慢排空时先标删、
// 重装 CreateService 撞「已标记删除」）。
func uninstallServiceByName(m *mgr.Mgr, name string, waitTimeout time.Duration) error {
	s, err := m.OpenService(name)
	if err != nil {
		return nil // 竞态：已不在——幂等零动作
	}
	defer s.Close()
	if st, serr := s.Query(); serr == nil && st.State != svc.Stopped {
		if _, serr := s.Control(svc.Stop); serr == nil {
			waitServiceState(s, svc.Stopped, waitTimeout)
		}
	}
	if err := s.Delete(); err != nil {
		return fmt.Errorf("删除服务 %s 失败: %w", name, err)
	}
	return nil
}

// waitServiceState 轮询等服务到达目标态（到时即返回，Delete 对 STOP_PENDING 态
// 服务仍可标记删除，SCM 停机后回收）。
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

// ─────────────────────────────────────────────────────────────────────────────
// 服务日志落点（T0/P1-1——NSSM AppStdout/AppStderr/AppRotate 能力接手）
// ─────────────────────────────────────────────────────────────────────────────

// svcLogRotateBytes 日志轮转阈值（候裁 d：10MB=NSSM AppRotateBytes 0xa00000 同量级）。
const svcLogRotateBytes = 10 << 20

// openServiceLog 服务日志落点（追加写）：dir/name 派生（keeper=keeper.json 同目录
// ——落点由 --config 绝对路径派生零新 flag，与 NSSM 时代同目录同名=排障路径零变化；
// serve=部署根 exe 目录——--config 可空三态下落点恒定义）。失败返回错误由调用面
// 降级 stderr 不阻启动（P1-1 修订项 2）。返回 *rotateWriter（Close 供测试/显式
// 收尾——服务进程正常退出路径经 Execute 生命周期收尾关闭，句柄不泄漏 temp 目录）。
func openServiceLog(dir, name string) (*rotateWriter, error) {
	if dir == "" {
		return nil, errors.New("落点目录为空（exe/配置目录解析失败形态）")
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &rotateWriter{dir: dir, name: name, maxBytes: svcLogRotateBytes, f: f}, nil
}

// rotateWriter 大小阈值简单轮转写柄（候裁 d）：写前查当前文件 size≥阈值→旧文件
// 改名带时间戳（NSSM AppRotateOnline 同款「在役轮转」语义）→新句柄续写。单进程
// 独占写前提（服务日志单写者）；文件段任何失败包内吸收并退役写柄——恒报成功，
// 不阻断 io.MultiWriter 后续 stderr 段（落点故障降级 stderr 的运行中形态）。
type rotateWriter struct {
	mu       sync.Mutex
	dir      string
	name     string
	maxBytes int64
	f        *os.File // nil=写柄已退役（文件段故障吸收态——后续写丢弃不误 stderr 段）
}

func (w *rotateWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f != nil {
		if st, err := w.f.Stat(); err == nil && st.Size() >= w.maxBytes {
			w.rotateLocked()
		}
		if w.f != nil {
			if _, err := w.f.Write(p); err != nil {
				w.f = nil // 写失败退役（后续日志走 stderr 段——降级不阻启动不阻运行）
			}
		}
	}
	return len(p), nil
}

// Close 关闭底层写柄（幂等）：服务进程 Execute 返回路径收尾（svc.Run 返回前——
// 进程将退，句柄显式关不赖系统回收）；测试面 temp 目录清理依赖。
func (w *rotateWriter) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f != nil {
		_ = w.f.Close()
		w.f = nil
	}
}

// rotateLocked 轮转收尾（调用方持锁）：旧句柄关闭+改名时间戳+新句柄追加续写；
// 改名失败=截断保底继续写（轮转失败不丢日志主路）；重开失败=写柄退役。
func (w *rotateWriter) rotateLocked() {
	_ = w.f.Close()
	old := filepath.Join(w.dir, w.name)
	if err := os.Rename(old, old+"."+time.Now().Format("20060102-150405")+".log"); err != nil {
		// 改名失败（外部读者占句柄等）：截断保底——日志连续性让位于可写性
		f, err := os.OpenFile(old, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			w.f = nil
			return
		}
		w.f = f
		return
	}
	f, err := os.OpenFile(old, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		w.f = nil
		return
	}
	w.f = f
}
