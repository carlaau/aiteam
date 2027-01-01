package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"aiteam/internal/config"
	"aiteam/internal/server"
	"aiteam/internal/store"
	"aiteam/internal/types"
)

// ErrUsage 各子命令共享的用法错误哨兵（serve/init/backup…）：子命令层标记
// flag 解析/参数校验失败，main 层据此以退出码 2 退出（§4.7：参数/用法错误=2，
// 运行期故障=1）。
var ErrUsage = errors.New("参数/用法错误")

// shutdownGracePeriod 优雅停机收敛上限（§9.5）：到时即强制收敛，不是死等。
const shutdownGracePeriod = 10 * time.Second

// defaultConfigFile 默认配置文件名（§4.6）：serve 未显式 --config 时在 exe 所在
// 目录（部署根）探测/首跑生成（序 9 部署结构拍平：CWD 基准退役——服务化部署
// NSSM/sc/systemd 常见 cwd=System32，会把库文件写进系统目录）；backup 等 CLI
// 维护命令仍按 CWD 探测同款文件名（本批边界：维护命令 CWD 语义不动）。
const defaultConfigFile = "aiteam-config.json"

// exeDir 返回服务端 exe 所在目录（部署根锚点，序 9 部署结构拍平 W1）。包级变量
// 以便测试换桩：go test 下 os.Executable() 返回测试二进制的临时构建路径，直接
// 探测会落 go-build 临时目录——测试注入 t.TempDir 才能隔离断言（W4 可注入点）。
var exeDir = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Dir(exe), nil
}

// RunServe 是 `aiteam serve [--config <path>]` 子命令入口：SIGINT/SIGTERM 经
// signal.NotifyContext 转成 ctx 取消（§9.5），与测试注入的 cancel 同构。
// v0.6-M64 W-B T2：`install-service`/`uninstall-service` 二级动词先行分流（服务
// 安装/卸载面——Windows-only，非 Windows 平台显式报错不静默；候裁 b=CLI 子命令
// 形态判据：零外部文件依赖+跨机拷贝即用+运维一致性权重）。
func RunServe(args []string) error {
	if len(args) > 0 && (args[0] == "install-service" || args[0] == "uninstall-service") {
		return runServeServiceCmd(args[0], args[1:])
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serve(ctx, args, nil)
}

// serve 装配并启动服务主链：解析（config 三态+db 基准 exe 目录，序 9 部署结构
// 拍平 W1/W2）→Load→Validate→Open→NewServer→Listen→Serve，阻塞至 ctx 取消
// （优雅停机）或服务异常退出。
//
// ready 非 nil 时在监听就绪后被调用、参数为实际监听地址——listen :0 随机端口
// 场景下这是测试拿到真实地址的唯一同步点（Listen 后从 net.Listener.Addr() 取）。
func serve(ctx context.Context, args []string, ready func(addr string)) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	configPath := fs.String("config", "", "配置文件路径（缺省探测 exe 同目录 aiteam-config.json，无则首跑自动生成；生成失败用内建默认）")
	// v0.6-M64 W-B T1 服务运行形态：--service=以 Windows SCM 服务形态运行
	// （svc.Handler——Stop/Shutdown 接既有 shutdown() 优雅停机语义；前台形态
	// 缺省零变化）。flag 定义跨平台（帮助文本可见），处理面平台分流：
	// 非 Windows=显式报「Windows-only 功能」（stub 定义，GOOS=linux 交叉编译过）。
	serviceMode := fs.Bool("service", false, "以 Windows 服务形态运行（SCM svc.Handler；仅供服务控制管理器拉起，交互终端请用前台形态）")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "用法: aiteam serve [--config <路径>] [--service]")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			// -h/--help：flag 包已输出用法，按 CLI 惯例视作成功（退出码 0）
			return nil
		}
		// flag 包已自行输出错误与用法（ContinueOnError），此处仅打标退出码语义
		return fmt.Errorf("%w: %v", ErrUsage, err)
	}
	// 位置参数拒绝：`aiteam serve myconfig.json` 忘打 --config 时曾被静默忽略、
	// 按默认配置启动（审查 Important 1）——多余位置参数一律报用法错误（§4.7 退 2）。
	if fs.NArg() > 0 {
		return fmt.Errorf("%w: 无法识别的位置参数 %q", ErrUsage, fs.Args())
	}
	// --service 平台分流（W-B T1）：服务形态不经 signal.NotifyContext（SCM 停机
	// 请求经 svc.ChangeRequest 转 cancel，SIGINT 面不适用服务进程）；ready 回调
	// 报 SCM START_RUNNING。非 Windows=stub 显式报错（W-B T1 stub 行为定义）。
	if *serviceMode {
		return runServiceMode(ctx, fs.Args(), *configPath)
	}

	// 解析基准（序 9 部署结构拍平 W1）：exe 所在目录=部署根。服务化部署（NSSM/sc/
	// systemd 常见 cwd=System32）曾把库文件写进系统目录——serve 链自此以 exe 目录为
	// 唯一基准：cwd 彻底出局（零 os.Getwd、零 CWD 相对解析、无兜底回落，防双语义
	// 并存）。exe 目录解析失败属理论边缘：部署根退化为空串，db 相对路径将按 CWD
	// 解析——部署语义退化，须在 Warn 日志明示（回落内建默认继续，不阻启动）。
	deployRoot, err := exeDir()
	if err != nil {
		slog.Warn("exe 目录解析失败，config/db 相对路径将按 CWD 解析（部署语义退化），回落内建默认继续启动", "err", err)
	}

	// 配置解析链（W1/W2）：显式 --config > exe 目录 aiteam-config.json > 内建默认。
	cfgPath := *configPath
	switch {
	case cfgPath != "":
		// 显式指定：不做探测、不生成——文件不存在/不可访问直接拒启（显式路径拼错
		// 时静默回落默认=配置改动静默失效，比拒启糟；Load 对缺失路径的静默默认
		// 语义不动， serve 层前置 Stat 把关）。
		if _, serr := os.Stat(cfgPath); serr != nil {
			return fmt.Errorf("%w: 配置文件不存在: %s（%v）", ErrUsage, cfgPath, serr)
		}
	case deployRoot != "":
		// 未显式：探测 exe 目录（部署根）下的默认配置文件。
		candidate := filepath.Join(deployRoot, defaultConfigFile)
		if _, serr := os.Stat(candidate); serr == nil {
			cfgPath = candidate // 已存在：加载，不覆盖（幂等）
		} else if werr := os.WriteFile(candidate, []byte(configExampleTemplate), 0o644); werr == nil {
			// 首跑自生成（W2）：与 config init 同一模板（单一来源），拷贝即跑
			slog.Info("已生成默认配置（_doc 说明可删，改后重启生效）", "config", candidate)
			cfgPath = candidate
		} else {
			// 生成失败（如只读目录）：告警后回落内建默认，不阻启动
			slog.Warn("默认配置生成失败，回落内建默认继续启动", "config", candidate, "err", werr)
		}
	}

	// 装配链 §4.6：加载配置→校验拒启
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("加载配置失败: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("配置校验失败: %w", err)
	}

	// db 路径解析（W1）：绝对路径照用；相对值相对 exe 目录（部署根）解析——默认值
	// db/aiteam.db 落 exe 目录 db/ 子目录，不再相对 CWD；父目录自动创建（失败拒启）。
	dbPath := cfg.DB.Path
	if !filepath.IsAbs(dbPath) {
		dbPath = filepath.Join(deployRoot, dbPath)
	}
	dbDir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		return fmt.Errorf("创建数据库目录 %s 失败: %w", dbDir, err)
	}

	// serve 单例锁（b1）：db 目录级 OS 独占锁，在开库之前取得——同库目录已有活
	// 实例时启动即拒（多实例同库互抢写入的防线）。defer 盖全后续早退路径（开库/
	// Listen 失败等 shutdown 链之外的所有 return）；优雅停机分支另显式 release
	// 一次（幂等，日志语义）。失败两类文案均退 1=普通 error（不包 ErrUsage——
	// 用法错才退 2，映射在 main 层 serveCmd）。
	lockPath := filepath.Join(dbDir, serveLockFile)
	lockAbs := lockPath
	if abs, absErr := filepath.Abs(lockPath); absErr == nil {
		lockAbs = abs
	}
	release, holder, lockErr := acquireServeLock(dbDir)
	if lockErr != nil {
		if errors.Is(lockErr, ErrLocked) {
			// 被占类：三要件文案（锁文件路径+持有者信息+按 PID 处置指引）。
			// 错误链在此有意截断（分类已在上方 errors.Is(lockErr, ErrLocked) 完成；
			// main 层仅认 ErrUsage，无需程序化区分）
			return errors.New(serveLockHeldMessage(lockAbs, holder, cfg.Listen))
		}
		// 创建失败类：系统错误如实上报，不附持有者诊断
		return fmt.Errorf("创建 serve 单例锁失败: %w", lockErr)
	}
	defer release()

	st, err := store.Open(dbPath)
	if err != nil {
		return fmt.Errorf("打开数据库失败: %w", err)
	}
	// 绑定表清理（task-cleanup-s6s7 T1）：迁移后顺手 prune 超期死窗行——启动低频
	// 面，失败仅 Warn 不阻塞启动（清理是治理面非正确性闸；30 天阈值+重开窗重声明
	// 自愈语义见运维册 §十四）。
	if n, perr := st.PruneBindings(types.NowUTC()); perr != nil {
		slog.Warn("绑定表启动清理失败（不阻塞启动）", "err", perr)
	} else if n > 0 {
		slog.Info("绑定表启动清理完成", "pruned", n)
	}

	handler := server.NewServer(st, cfg, server.Version)

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		_ = st.Close()
		// v0.6-M64 W-B T3 端口占用显式化（任务书验收锚「脱管不可能再静默」）：
		// bind 失败文案增强——报占用 pid（命令行 netstat 探测，serveLockHeldMessage
		// netstat 先例同型零依赖，候裁 c；探测失败降级教学句不含 pid）+孤儿处置教学句。
		return fmt.Errorf("监听 %s 失败: %w%s", cfg.Listen, err, portHeldHint(cfg.Listen))
	}

	// db 绝对路径（横幅与摘要回写共用）：解析失败回落原值不阻塞启动
	dbAbs := dbPath
	if abs, absErr := filepath.Abs(dbAbs); absErr == nil {
		dbAbs = abs
	}
	// Listen 成功后回写完整持有者摘要（C1 裁量）：listen/db 补齐后第二实例被拒的
	// 诊断才含 listen（对齐 spec 报错示例）；尽力而为，失败仅 Warn 不影响启动
	rewriteServeLockSummary(dbDir, ln.Addr().String(), dbAbs)

	srv := &http.Server{Handler: handler}
	if ready != nil {
		ready(ln.Addr().String())
	}
	// 启动横幅：db/config/锁文件一律打印已解析的绝对路径——部署根语义下落点一眼
	// 可辨（库文件写进系统目录事故的防线之二：看日志即知落点异常）；解析失败回落
	// 原值不阻塞启动。生成失败回落内建默认时 config 显示 <内建默认>。
	cfgSrc := cfgPath
	if cfgSrc == "" {
		cfgSrc = "<内建默认>"
	} else if abs, absErr := filepath.Abs(cfgSrc); absErr == nil {
		cfgSrc = abs
	}
	slog.Info("aiteam 服务已启动", "listen", ln.Addr().String(), "db", dbAbs, "config", cfgSrc, "version", server.Version, "lock", lockAbs)

	serveErr := make(chan error, 1) // 带缓冲：停机路径不读它，Serve goroutine 不泄漏
	go func() { serveErr <- srv.Serve(ln) }()

	select {
	case err := <-serveErr: // Serve 先于停机信号退出（如监听被系统回收）
		_ = st.Close()
		// 防御分支（审查 Minor 3）：当前结构下 ErrServerClosed 只在 Shutdown 后
		// 由 Serve 返回，走 ctx.Done 分支收尾不会到此；保留以对冲未来重构
		// 改变收尾顺序。
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("服务异常退出: %w", err)
	case <-ctx.Done():
		serr := shutdown(srv, st)
		// 优雅停机路径显式释放单例锁（幂等，defer 兜底不变）：锁的存续盖到全部
		// in-flight 请求收敛之后，「已释放」日志落在本调用处
		release()
		slog.Info("serve 单例锁已释放", "lock", lockAbs)
		return serr
	}
}

// shutdown 优雅停机（§9.5）：Shutdown 等 in-flight 请求收敛、上限 10s；
// 超时也继续关库退出——10s 是收敛上限不是死等。
func shutdown(srv *http.Server, st *store.Store) error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGracePeriod)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = st.Close()
		slog.Warn("aiteam 服务停机超时/失败，已强制收敛", "err", err)
		return fmt.Errorf("优雅停机未在 %s 内收敛: %w", shutdownGracePeriod, err)
	}
	if err := st.Close(); err != nil {
		return fmt.Errorf("关闭数据库失败: %w", err)
	}
	slog.Info("aiteam 服务已优雅停机")
	return nil
}

// serveLockHeldMessage 构造单例锁被占的报错文案（spec 三要件：锁文件路径+持有者
// 信息+按 PID 处置指引）：持有者摘要解析出 pid 则如例格式化，listen 在位则附
// （取锁后未及 Listen 即退出的残留只有 pid）；摘要读取失败/为空/不可解析降级
// 「持有者信息不可读」，句式结构不变。netstat 定位端口优先取持有者 listen 的
// 端口，缺省回落本次配置监听端口；随机端口（:0）无定位意义，省略命令提示。
func serveLockHeldMessage(lockPath, holder, cfgListen string) string {
	port := ""
	if _, p, err := net.SplitHostPort(cfgListen); err == nil && p != "0" {
		port = p
	}
	holderText := "持有者信息不可读"
	var info serveLockInfo
	if holder != "" && json.Unmarshal([]byte(holder), &info) == nil && info.PID > 0 {
		holderText = fmt.Sprintf("持有者 pid=%d", info.PID)
		if info.Listen != "" {
			holderText += "，listen " + info.Listen
			if _, p, err := net.SplitHostPort(info.Listen); err == nil {
				port = p
			}
		}
	}
	hint := ""
	if port != "" {
		hint = fmt.Sprintf("（netstat -ano | findstr :%s）", port)
	}
	return fmt.Sprintf("serve 单例锁被占：本库目录已有实例在跑（%s，锁=%s）——多实例同库会互抢写入，如为残留进程请按 PID 处置（taskkill /PID <pid> 后重启服务；端口占用定位%s）",
		holderText, lockPath, hint)
}

// rewriteServeLockSummary Listen 成功后回写完整持有者摘要（C1 裁量）：把取锁时点
// 的摘要（pid/db_dir/start_at）补上 listen（实际监听地址）与 db（库文件绝对路径）。
// 新开句柄在锁字节之后截断重写（口径同 writeServeLockSummary：Truncate+WriteAt，
// 绕开锁字节，排他性不受影响）；尽力而为——任何失败仅 Warn，不影响启动。
func rewriteServeLockSummary(dbDir, listen, db string) {
	f, err := os.OpenFile(filepath.Join(dbDir, serveLockFile), os.O_WRONLY, 0o644)
	if err != nil {
		slog.Warn("serve 锁摘要回写打开失败（不影响启动）", "err", err)
		return
	}
	defer func() { _ = f.Close() }()
	b, err := json.Marshal(serveLockInfo{
		PID:     os.Getpid(),
		DBDir:   dbDir,
		Listen:  listen,
		DB:      db,
		StartAt: time.Now().Format(time.RFC3339),
	})
	if err != nil {
		slog.Warn("serve 锁摘要回写序列化失败（不影响启动）", "err", err)
		return
	}
	if err := f.Truncate(serveLockSummaryOffset); err != nil {
		slog.Warn("serve 锁摘要回写截断失败（不影响启动）", "err", err)
		return
	}
	if _, err := f.WriteAt(b, serveLockSummaryOffset); err != nil {
		slog.Warn("serve 锁摘要回写失败（不影响启动）", "err", err)
	}
}
