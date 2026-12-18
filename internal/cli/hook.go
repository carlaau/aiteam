// hook.go —— `aiteam hook` 命令族（v0.5.2 Phase 1 T1：zcode 宿主 hook 观测层）。
// zcode hook 机制：事件触发时宿主把 JSON 写 hook 命令 stdin，stdout 输出的 JSON
// 经宿主校验后注入会话（systemMessage/additionalContext），hook 出错宿主默认放行
// 不阻塞回合。本命令族=纯观测层：只写本地产物+尽力自检补挂，stdout 零输出
// （候裁裁定：不注入 additionalContext），除用法错外恒 exit 0。
//
//   - hook heartbeat（Stop hook 入口）：写 ~/.aiteam/heartbeat/<p>_<c>_<s>_<r>.json
//     心跳文件（mtime 即心跳信号，消费方只看 mtime；内容=单行 JSON 人机双读）+
//     哨兵自检——serve 查本坐标无活哨兵时 spawn `aiteam watch` detached 后台补挂
//     （非 --force，永不顶替；keeper 同款纪律），任何失败降级 stderr 诊断+跳过；
//   - hook action（PostToolUse hook 入口）：向工作区 .aiteam/events.jsonl 追加
//     单行动作事件（工具名+摘要，stdin tool_input 宽松提取）。
//
// 可测性裁定（任务书）：stdin 源（hookStdin）与「查哨兵态」（sentinelProbeFn）/
// 「spawn watch」（spawnWatchFn）三处包级函数变量，真实现赋默认值，测试注入替身。
//
// 哨兵自检复用面：活性判定=GET /api/v1/status?mode=column（internal/cli/status.go
// statusData 同构镜像直用），判活循环与 internal/keeper/loop.go querySentinelAlive
// 同型（session 三键匹配+sentinel role 匹配且 alive）；补挂命令行与 keeper
// loop.go spawnWatch 同构（watch+身份四参+--json+--server/--token 顶格，恒不含
// --force）。分离式起跑不含进程树簿记（树归组/树杀管理面见 internal/keeper/
// proc.go——观测层一次性 spawn 后即退，无停机管理职责，不引入其复杂度）。
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aiteam/internal/client"

	"aiteam/internal/store"
)

// 常量面。
const (
	// hookHeartbeatDirName ~/.aiteam 下心跳目录段（缺省根=~/.aiteam/heartbeat，
	// home 解析经 os.UserHomeDir）。
	hookHeartbeatDirName = "heartbeat"
	// hookEventsFileName action 事件 JSONL 文件名（落 <工作区根>/.aiteam/ 下）。
	hookEventsFileName = "events.jsonl"
	// hookSummaryMaxRunes 动作摘要回退提取的截断上限（字符，rune 粒度——防切碎
	// 多字节中文产出非法 UTF-8 事件行）。
	hookSummaryMaxRunes = 200
	// hookProbeTimeout 哨兵自检 probe 链限时（P3-1 批内修复）：自检是增值面非
	// 正确性闸，client 默认 30s 全局请求超时在黑洞路由场景会拖死宿主 hook 回合
	// ——观测层自检限时收敛到 3s，到点降级跳过。
	hookProbeTimeout = 3 * time.Second
	// hookStdinMaxBytes hook 入口 stdin 读取上限：宿主 PostToolUse input 含
	// toolResponse 可较大，取 client.maxRespBodyBytes 同量级防御（8MB）——超限
	// 视同无效输入宽松丢弃（观测层解析面零信任）。
	hookStdinMaxBytes = 8 << 20
)

// hook 注入面（包级变量：真实现赋默认值，测试替换替身，生产代码勿改）。
var (
	// hookStdin hook 入口读宿主输入的 stdin 源。
	hookStdin io.Reader = os.Stdin
	// sentinelProbeFn 查本坐标哨兵活性（默认=probeSentinelAlive status 查询）。
	sentinelProbeFn = probeSentinelAlive
	// spawnWatchFn 补挂 watch 后台哨兵（默认=spawnWatchDetached 本体起跑）。
	spawnWatchFn = spawnWatchDetached
)

// ─────────────────────────────────────────────────────────────────────────────
// 组级分发（main.go 一级词入口；未实现动词报用法错误退 2，为后续批次预留扩展位）
// ─────────────────────────────────────────────────────────────────────────────

// RunHookGroup `aiteam hook <动词>` 分发（v0.5.2 Phase 1 T1 hook 观测层）。
func RunHookGroup(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法: aiteam hook <heartbeat|action> [参数]（hook 观测层：heartbeat=zcode Stop hook 入口，action=PostToolUse hook 入口；"+identityUsage+"）")
		return 2
	}
	switch args[0] {
	case "heartbeat":
		return runHookHeartbeat(context.Background(), args[1:], "")
	case "action":
		return runHookAction(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "ERROR: 未知 hook 动词 %q\n用法: aiteam hook <heartbeat|action>\n", args[0])
		return 2
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// hook heartbeat（Stop hook 入口）
// ─────────────────────────────────────────────────────────────────────────────

// runHookHeartbeat heartbeat 命令主链：①读 stdin（宽松）→②写心跳文件（主职）→
// ③哨兵自检+补挂（尽力而为）。退出码：用法错（flag/身份四参）退 2（§4.7 fail
// 风格）；其余任何失败=stderr 一行诊断+降级继续/跳过，恒 exit 0——观测层绝不
// 阻塞宿主回合（hook 出错宿主默认放行）。
func runHookHeartbeat(ctx context.Context, args []string, serverOverride string) int {
	fs := newFlagSet("aiteam hook heartbeat",
		"用法: aiteam hook heartbeat "+identityUsage+" [--server <url>] [--heartbeat-dir <目录>]（zcode Stop hook 入口：写心跳文件+哨兵自检补挂，观测层恒 exit 0 除用法错）")
	var id identityFlags
	var heartbeatDir string
	registerCommonFlags(fs, &id)
	fs.StringVar(&heartbeatDir, "heartbeat-dir", "", "心跳根目录（缺省 ~/.aiteam/heartbeat；测试注入用）")
	if proceed, exit := parseFlags(fs, args); !proceed {
		return exit
	}
	// ① 读 stdin（宽松契约，M-60 T1 提前——绑定解析回落需要 stdin session_id）：
	//    宿主 Stop hook input JSON 取 sessionId（session_id 主形态/sessionId 容错
	//    形态）；空 stdin/坏 JSON/超限=零值忽略不报错。
	in := parseHookStdin(hookStdin)
	ident, err := validateIdentity(id)
	if err != nil {
		// M-60 Phase B T1（task-m60-phaseb）绑定解析式：显式缺→stdin session_id
		// 凭据头-only→serve 回显契约双头取绑定四元组（与 CLI env/MCP _meta hop1
		// 同构）；stdin 无 id=用法错退 2（现状零破坏）；未命中/解析失败=stderr
		// 诊断+降级 exit 0（观测层恒 0 惯例——T0 实证覆盖面=主窗 only）。
		resolved, hit, rerr := resolveHookBoundIdentity(ctx, id, in, serverOverride)
		if rerr != nil {
			return fail(rerr)
		}
		if !hit {
			return 0
		}
		ident = resolved
	}

	// ② 心跳文件落位（主职）：mtime 即心跳信号——消费方只看 mtime，内容为单行
	//    JSON 人读机读双用。写失败=stderr 一行诊断降级继续（补挂链路独立于落盘，
	//    不因本步失败而放弃自检）。
	dir, err := resolveHeartbeatDir(heartbeatDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aiteam hook heartbeat: %v\n", err)
	} else if err := writeHeartbeatFile(dir, ident, in.sessionID); err != nil {
		fmt.Fprintf(os.Stderr, "aiteam hook heartbeat: 心跳文件写入失败: %v\n", err)
	}

	// ③ 哨兵自检+自动补挂（尽力而为，任何失败降级跳过——见 hookEnsureSentinel）。
	hookEnsureSentinel(ctx, id, ident, serverOverride)
	return 0
}

// resolveHeartbeatDir 心跳根目录解析：--heartbeat-dir 显式覆盖优先（测试注入面），
// 缺省 ~/.aiteam/heartbeat（home 解析失败报错——降级诊断链，不 usage 错）。
func resolveHeartbeatDir(override string) (string, error) {
	if override != "" {
		return override, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("心跳目录解析失败: %w", err)
	}
	return filepath.Join(home, ".aiteam", hookHeartbeatDirName), nil
}

// heartbeatFile 心跳文件内容（单行 JSON；mtime 才是消费信号，内容为人读机读双用
// 的自描述注记）。session_id 如有（stdin sessionId）否则键缺席（omitempty）。
type heartbeatFile struct {
	Timestamp string `json:"timestamp"` // RFC3339 本地时刻
	Project   string `json:"project"`
	Column    string `json:"column"`
	Session   string `json:"session"`
	Role      string `json:"role"`
	SessionID string `json:"session_id,omitempty"`
}

// hookSanitizeNamePart 心跳文件名段净化（P2-2 批内修复）：逐 rune 白名单保留
// [A-Za-z0-9._-]，其余（路径分隔符 / \\、盘符冒号 :、空白与全角等）一律替换
// '_'——分隔符消亡=产物收敛单文件，目录不逃逸。只作用落名；JSON 内容字段保留
// 原文不丢信息（消费方读 mtime，内容为人读机读双用注记）。
func hookSanitizeNamePart(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			return r
		default:
			return '_'
		}
	}, s)
}

// writeHeartbeatFile 覆盖写心跳文件（恒单行——每 Stop 事件整文件重写，非追加；
// 目录不存在自动建 0755）。文件名 <project>_<column>_<session>_<role>.json（各
// 段经 hookSanitizeNamePart 净化——四参来自外部输入，直拼可被路径分隔符/冒号
// 打穿产物落点，P2-2 批内修复），JSON 内容字段保留原文。
func writeHeartbeatFile(dir string, ident client.Identity, sessionID string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("心跳目录创建失败: %w", err)
	}
	line, err := json.Marshal(heartbeatFile{
		Timestamp: time.Now().Format(time.RFC3339),
		Project:   ident.Project,
		Column:    ident.Column,
		Session:   ident.Session,
		Role:      ident.Role,
		SessionID: sessionID,
	})
	if err != nil {
		return fmt.Errorf("心跳内容序列化失败: %w", err)
	}
	name := hookSanitizeNamePart(ident.Project) + "_" + hookSanitizeNamePart(ident.Column) + "_" +
		hookSanitizeNamePart(ident.Session) + "_" + hookSanitizeNamePart(ident.Role) + ".json"
	return os.WriteFile(filepath.Join(dir, name), append(line, '\n'), 0o644)
}

// resolveHookBoundIdentity hook 通道绑定解析（M-60 Phase B T1）：stdin session_id
// 形态校验同双闸→buildClient（零身份——凭据头 only）→resolveBoundIdentity 两跳
// hop1（serve 回显契约双头，Phase A T2 唯一契约源）。返回 (ident, hit, err)：
// hit=true=绑定四元组；hit=false+err=nil=未命中/解析失败（stderr 已诊断，调用方
// 降级 exit 0）；err≠nil=用法错（stdin 无 id——调用方 fail 退 2 现状口径）。
func resolveHookBoundIdentity(ctx context.Context, id identityFlags, in hookStdinFields, serverOverride string) (client.Identity, bool, error) {
	sid := strings.TrimSpace(in.sessionID)
	if sid == "" {
		return client.Identity{}, false, fmt.Errorf("%w: 缺少必填身份参数: --project, --column, --session, --role（且 stdin 无 session_id 可绑定解析）", ErrUsage)
	}
	if err := store.ValidateHostSessionID(sid); err != nil {
		// 形态坏（子代理 id/直配字面量）=降级非用法错——stdin 宿主输入零信任，
		// 观测层宽松契约：stderr 诊断+跳过。
		const diagBad = "aiteam hook: 窗凭据形态不合法跳过绑定解析: %v\n"
		fmt.Fprintf(os.Stderr, diagBad, err)
		return client.Identity{}, false, nil
	}
	c, err := buildClient(id, client.Identity{}, serverOverride)
	if err != nil {
		const diagClient = "aiteam hook: 客户端构造失败跳过绑定解析: %v\n"
		fmt.Fprintf(os.Stderr, diagClient, err)
		return client.Identity{}, false, nil
	}
	ident, err := resolveBoundIdentity(ctx, c, sid)
	if err != nil {
		const diagBind = "aiteam hook: 绑定解析失败跳过（%v）——该窗首次使用请显式传身份四参，成功一次即服务端绑定\n"
		fmt.Fprintf(os.Stderr, diagBind, err)
		return client.Identity{}, false, nil
	}
	return ident, true, nil
}

// hookEnsureSentinel 哨兵自检+自动补挂（尽力而为，任何失败 stderr 一行诊断+跳过
// ——绝不失败整命令）：查本坐标哨兵态（sentinelProbeFn），有活哨兵=零动作
// （「不顶替」纪律，keeper 同款）；无活哨兵=spawnWatchFn 起跑 detached watch
// 后台哨兵（非 --force）。客户端构造失败（连接配置链损坏）同降级——自检是增值
// 面非正确性闸，心跳文件（主职）已在前序步骤落位。
func hookEnsureSentinel(ctx context.Context, id identityFlags, ident client.Identity, serverOverride string) {
	c, err := buildClient(id, ident, serverOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aiteam hook heartbeat: 客户端构造失败跳过哨兵自检: %v\n", err)
		return
	}
	// probe 链限时（P3-1 批内修复）：自检失败面降级跳过（见下），但 30s 级等待
	// 本身会拖死宿主 hook 回合——黑洞路由场景限时收敛，到点走同一条降级路。
	probeCtx, cancel := context.WithTimeout(ctx, hookProbeTimeout)
	defer cancel()
	alive, err := sentinelProbeFn(probeCtx, c, ident)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aiteam hook heartbeat: 哨兵活性查询失败跳过补挂: %v\n", err)
		return
	}
	if alive {
		return // 有活哨兵（他人值守或 keeper 在途子哨兵）——不顶替
	}
	if err := spawnWatchFn(ident, c.BaseURL, c.Token); err != nil {
		fmt.Fprintf(os.Stderr, "aiteam hook heartbeat: 补挂 watch 失败: %v\n", err)
	}
}

// buildWatchArgs 补挂 watch 命令行构建（纯函数）：keeper loop.go spawnWatch 的
// R3.6 命令行逐字同构——watch 子命令+身份四参+--json+--server/--token 显式顶格，
// 参数数组直 exec（不经 shell）；恒不含 --force（keeper 永不顶替既有哨兵同款）。
func buildWatchArgs(ident client.Identity, server, token string) []string {
	return []string{
		"watch",
		"--project", ident.Project,
		"--column", ident.Column,
		"--session", ident.Session,
		"--role", ident.Role,
		"--json",
		"--server", server,
		"--token", token,
	}
}

// spawnWatchDetached detached 后台起跑 watch 哨兵补挂（spawnWatchFn 默认真实现）：
// 本体=os.Executable()（keeper spawnBin 解析惯例同源）；stdin/stdout/stderr 均
// 不接管道（子进程是独立值守进程，零输出回灌 hook 面）；Start 后不 Wait——hook
// 进程即刻退出，子进程交系统接管（观测层一次性起跑，无停机管理职责；进程树归组
// 与树杀管理面见 internal/keeper/proc.go，本处不引入其簿记复杂度）。
// 分离执行面经 spawnDetached 平台钩子（hook_spawn_windows.go / hook_spawn_other.go
// buildtag 拆分，P3-2 防御性修复）——Windows 带 BREAKAWAY+DETACHED 脱离宿主
// kill-on-close Job（被拒回退仅 DETACHED），非 Windows 兜底原样；args 构建面
// （buildWatchArgs）平台无关零变化。
func spawnWatchDetached(ident client.Identity, server, token string) error {
	bin, err := os.Executable()
	if err != nil {
		return fmt.Errorf("解析当前进程可执行文件失败: %w", err)
	}
	if err := spawnDetached(bin, buildWatchArgs(ident, server, token)); err != nil {
		return fmt.Errorf("spawn watch 子进程失败: %w", err)
	}
	return nil
}

// probeSentinelAlive 经 HTTP 查该坐标哨兵行活性（sentinelProbeFn 默认真实现）：
// GET /api/v1/status?mode=column（身份四头经 client.Do 注入），载荷解析复用
// status.go statusData 同构镜像；判活循环与 keeper loop.go querySentinelAlive
// 同型——project+column+name 三键匹配的会话条目中存在 role 匹配且 alive=true
// 的哨兵行=有活哨兵；无行/全 dead=无活哨兵。
func probeSentinelAlive(ctx context.Context, c *client.Client, ident client.Identity) (bool, error) {
	q := url.Values{}
	q.Set("mode", "column")
	q.Set("project", ident.Project)
	q.Set("column", ident.Column)
	var ov statusData
	if err := c.Do(ctx, http.MethodGet, "/api/v1/status?"+q.Encode(), nil, &ov); err != nil {
		return false, fmt.Errorf("status 查询失败: %w", err)
	}
	for _, p := range ov.Projects {
		for _, s := range p.Sessions {
			if s.Project != ident.Project || s.Column != ident.Column || s.Name != ident.Session {
				continue
			}
			for _, sen := range s.Sentinels {
				if sen.Role == ident.Role && sen.Alive {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// hook action（PostToolUse hook 入口）
// ─────────────────────────────────────────────────────────────────────────────

// hookEventFile action 事件行 JSON 结构（字段序=marshal 序，单行落 JSONL；
// ts=RFC3339 本地时刻；session_id 如有否则键缺席——heartbeatFile 同款口径）。
type hookEventFile struct {
	Ts        string `json:"ts"`
	Project   string `json:"project"`
	Column    string `json:"column"`
	Session   string `json:"session"`
	Role      string `json:"role"`
	Tool      string `json:"tool"`
	Summary   string `json:"summary"`
	SessionID string `json:"session_id,omitempty"`
}

// runHookAction action 命令主链：读 stdin（宽松）→定工作区根→组事件行→追加
// events.jsonl。退出码：用法错（flag/身份四参）退 2（§4.7 fail 风格）；写失败=
// stderr 一行诊断+exit 0（观测层永不阻塞业务回合）；stdout 恒零输出。
// --server/--token 公共 flag 在册但不消费（本命令零网络面——registerCommonFlags
// 镜像收敛惯例优先，不拆自定义四参注册）。
func runHookAction(args []string) int {
	// --summary 走 fs 级局部占位豁免（newFlagSet 可变参，P2-1 批内修复裁定）：
	// 自由文本动作摘要合法含尖括号（如「修复 <div> 渲染」「List<int> 泛型」，
	// b8-W1 --body/--on-hit 同性质先例）——豁免只作用于本命令本 flag，不进全局
	// 名单：progress 命令同名 --summary 的占位防线原样保持（防回归锚=
	// TestProgressSummaryPlaceholderStillRejected）。
	fs := newFlagSet("aiteam hook action",
		"用法: aiteam hook action "+identityUsage+" [--tool <名>] [--summary <文本>] [--events-dir <目录>]（zcode PostToolUse hook 入口：追加动作事件 JSONL，观测层恒 exit 0 除用法错）",
		"summary")
	var id identityFlags
	var tool, summary, eventsDir string
	registerCommonFlags(fs, &id)
	fs.StringVar(&tool, "tool", "", "工具名（缺省取 stdin tool_name，再缺省 unknown）")
	fs.StringVar(&summary, "summary", "", "动作摘要（缺省从 stdin tool_input 提取 file_path/command 首行截 200 字符）")
	fs.StringVar(&eventsDir, "events-dir", "", ".aiteam 目录定位覆盖（缺省=工作区根/.aiteam；测试注入用）")
	if proceed, exit := parseFlags(fs, args); !proceed {
		return exit
	}
	// M-60 Phase B T1：stdin 提前（绑定解析回落需要）——定位与身份解析共用一次
	// 宽松解析。
	in := parseHookStdin(hookStdin)
	ident, err := validateIdentity(id)
	if err != nil {
		// 绑定解析式（同 heartbeat 口径）：未命中/失败=stderr 诊断+跳过落行
		// exit 0（身份缺=行无归属坐标，不落孤儿行）；stdin 无 id=用法错退 2。
		resolved, hit, rerr := resolveHookBoundIdentity(context.Background(), id, in, "")
		if rerr != nil {
			return fail(rerr)
		}
		if !hit {
			return 0
		}
		ident = resolved
	}

	// 工作区根定位：stdin cwd 优先（宿主工作区语义），回退进程 cwd；--events-dir
	// 显式给=直接作 .aiteam 目录（测试注入面）。
	aiteamDir := eventsDir
	if aiteamDir == "" {
		root := in.cwd
		if root == "" {
			// 进程 cwd 解析失败不再静默（P3-4 批内修复）：stderr 一行诊断对齐
			// 「任何失败 stderr 一行」口径；root 保持空=落相对 .aiteam，后续写
			// 失败再走既有写失败诊断链（行为面不变，只补首因可见性）。
			wd, err := os.Getwd()
			if err != nil {
				fmt.Fprintf(os.Stderr, "aiteam hook action: 进程工作目录解析失败: %v\n", err)
			} else {
				root = wd
			}
		}
		aiteamDir = filepath.Join(root, ".aiteam")
	}

	// 事件行组装：tool/summary 走三级回退链（显式 flag > stdin 提取 > 兜底）。
	effTool := tool
	if effTool == "" {
		effTool = in.toolName
	}
	if effTool == "" {
		effTool = "unknown"
	}
	effSummary := summary
	if effSummary == "" {
		effSummary = hookExtractSummary(in)
	}
	line, err := json.Marshal(hookEventFile{
		Ts:        time.Now().Format(time.RFC3339),
		Project:   ident.Project,
		Column:    ident.Column,
		Session:   ident.Session,
		Role:      ident.Role,
		Tool:      effTool,
		Summary:   effSummary,
		SessionID: in.sessionID,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "aiteam hook action: 事件行序列化失败: %v\n", err)
		return 0
	}

	// 追加落盘（O_APPEND|O_CREATE 单次 Write，mirror appendFile 同款低频并发
	// 口径）；任何失败=stderr 一行诊断+exit 0。
	path := filepath.Join(aiteamDir, hookEventsFileName)
	if err := os.MkdirAll(aiteamDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "aiteam hook action: 事件目录创建失败: %v\n", err)
		return 0
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aiteam hook action: 事件文件打开失败: %v\n", err)
		return 0
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		fmt.Fprintf(os.Stderr, "aiteam hook action: 事件写入失败: %v\n", err)
		return 0
	}
	if err := f.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "aiteam hook action: 事件文件关闭失败: %v\n", err)
	}
	return 0
}

// hookExtractSummary 摘要回退提取：stdin tool_input 的 file_path 优先（Edit/
// Write 类动作）、command 次之（Bash 类动作）——各取首行截 200 字符；两者皆缺=
// 空串（事件行 summary 落空串，消费方按无摘要口径处理）。
func hookExtractSummary(in hookStdinFields) string {
	src := in.filePath
	if src == "" {
		src = in.command
	}
	return hookFirstLineTruncated(src, hookSummaryMaxRunes)
}

// hookFirstLineTruncated 取首行并按 rune 粒度截断（\n 切分+\r 尾剥离——CRLF
// 输入同样落首行；多字节安全截断防非法 UTF-8 事件行）。
func hookFirstLineTruncated(s string, maxRunes int) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSuffix(s[:i], "\r")
	}
	runes := []rune(s)
	if len(runes) > maxRunes {
		runes = runes[:maxRunes]
	}
	return string(runes)
}

// ─────────────────────────────────────────────────────────────────────────────
// hook stdin 宽松解析（heartbeat/action 共用——宿主输入零信任面）
// ─────────────────────────────────────────────────────────────────────────────

// hookStdinFields hook 入口 stdin 宽松解析产物（零值=无有效输入——空 stdin/坏
// JSON/超限一律静默降级为零值，观测层解析面不报错）。键形双覆盖：zcode hook
// input 文档口径 snake_case（session_id/tool_name/tool_input）为主形态，camelCase
// （sessionId/toolName/toolInput）容错——取值面依序取首个非空命中。
type hookStdinFields struct {
	sessionID string // 宿主会话 id（session_id / sessionId）
	cwd       string // 宿主工作区目录（action 工作区根定位优先源）
	toolName  string // PostToolUse 工具名（tool_name / toolName）
	filePath  string // tool_input.file_path（Edit/Write 类动作摘要提取源）
	command   string // tool_input.command（Bash 类动作摘要提取源）
}

// parseHookStdin 宽松解析宿主 stdin：读至上限（超限视同无效整体丢弃）、JSON
// 解析失败/空输入返回零值——宽松契约「解析失败/空 stdin 不报错（忽略）」。
func parseHookStdin(r io.Reader) hookStdinFields {
	var f hookStdinFields
	if r == nil {
		return f
	}
	data, err := io.ReadAll(io.LimitReader(r, hookStdinMaxBytes+1))
	if err != nil || len(data) == 0 || len(data) > hookStdinMaxBytes {
		return f
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return f
	}
	f.sessionID = hookStrField(raw, "session_id", "sessionId")
	f.cwd = hookStrField(raw, "cwd")
	f.toolName = hookStrField(raw, "tool_name", "toolName")
	ti, _ := hookMapField(raw, "tool_input", "toolInput")
	f.filePath = hookStrField(ti, "file_path")
	f.command = hookStrField(ti, "command")
	return f
}

// hookStrField 依序取首个非空字符串键值（键形容错取值公共骨架）。
func hookStrField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// hookMapField 依序取首个对象键值（tool_input 双键形取值）。
func hookMapField(m map[string]any, keys ...string) (map[string]any, bool) {
	for _, k := range keys {
		if v, ok := m[k].(map[string]any); ok {
			return v, true
		}
	}
	return nil, false
}
