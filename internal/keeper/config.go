// Package keeper 实现 keeper 无人值守执行端（M-44/b1 批）：配置面（本文件）、
// 常驻主环、命中 spawn 链与进程树管理（b1 后续任务文件）。
//
// 本文件承载 spec R1（keeper 配置面，验收 AC1）：keeper.json 加载与缺省补全、
// 校验两段式 API——ValidateConfig（本地七项+db 预检+server/token 必填，零 HTTP）
// 与 ValidateAgainstServer（探活+项目栏目实存，HTTP）；最终启动校验=两段串联
// （T3 RunKeeper 消费）。两段分开便于单测以 httptest 桩注入服务端。
package keeper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aiteam/internal/types"
)

// ─────────────────────────────────────────────────────────────────────────────
// 专属 User-Agent 横切面（AC4③ 断言基座）
//
// keeper 发出的全部 HTTP 请求必须带 UA=aiteam-keeper/<版本>——E2E 以 temp serve
// 访问日志 User-Agent 区分「keeper 进程请求」与「回合内 AI 自跑 poll」，断言
// keeper 进程零信箱接口调用。T3/T4 主环与读信必须复用本文件 doRequest 保证一致。
// ─────────────────────────────────────────────────────────────────────────────

// userAgentPrefix keeper 专属 UA 前缀。
const userAgentPrefix = "aiteam-keeper/"

// KeeperUserAgentVersion UA 版本段注入点：缺省 "dev"，发行构建经 ldflags
// -X 覆写（同 internal/server.Version 的注入形态）。测试可临时改写（t.Cleanup 还原）。
var KeeperUserAgentVersion = "dev"

// UserAgent 返回 keeper 全部 HTTP 请求的专属 UA（aiteam-keeper/<版本>）。
func UserAgent() string { return userAgentPrefix + KeeperUserAgentVersion }

// bearerPrefix Authorization 头 Bearer 方案前缀（§2.1 鉴权契约，与 client 包
// BearerPrefix 同值——不 import internal/client：keeper 与 CLI 地址查找链彻底
// 分离，server/token 只认配置文件显式值）。
const bearerPrefix = "Bearer "

// keeperHTTPTimeout keeper 缺省 HTTP 客户端整请求超时（对齐 client.NewClient
// 30s 口径：连接拒绝即刻失败，网络黑洞靠超时收敛）。
const keeperHTTPTimeout = 30 * time.Second

// newKeeperHTTPClient keeper 缺省 HTTP 客户端：30s 超时+重定向一律不跟随
// （ErrUseLastResponse——误指向反代等配置错误立刻可见，不静默跟随）。
func newKeeperHTTPClient() *http.Client {
	return &http.Client{
		Timeout: keeperHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// doRequest keeper 统一 HTTP 封装：每个请求注入专属 UA（AC4③）+Accept JSON+
// Bearer token（token 空则不注入）。T3 主环、T4 读信复用同一封装保证 UA 一致。
// httpc 传 nil 用缺省客户端（测试可注入 httptest 桩的 Client）。
func doRequest(ctx context.Context, httpc *http.Client, token, method, rawURL string) (*http.Response, error) {
	return doRequestHeaders(ctx, httpc, token, method, rawURL, nil)
}

// identityHeaders 坐标身份四头（b1-T6 实机回写单源）：服务端心跳中间件对非豁免
// 端点强制 X-Aiteam-Project/Column/Session/Role（缺任一=400 missing_header）——
// keeper 三条 HTTP 读链（配置校验栏目查询/历史接口读信与基线取值/巡检活性判定）
// 经此携带坐标身份；ping 探活在豁免表，不带四头。
func identityHeaders(t KeeperTarget) map[string]string {
	return map[string]string{
		"X-Aiteam-Project": t.Project,
		"X-Aiteam-Column":  t.Column,
		"X-Aiteam-Session": t.Session,
		"X-Aiteam-Role":    t.Role,
	}
}

// doRequestHeaders doRequest 的带额外头变体（b1-T6 实机回写增量）：extraHeaders
// 逐键 Set 到请求头（UA/Accept/Authorization 之外的面）——服务端心跳中间件对
// 非豁免端点强制身份四头（见 identityHeaders 单源）。读信/基线取值/活性判定
// 调用点已同步切换本变体；doRequest 旧签名保留给 ping 探活（豁免端点）。
func doRequestHeaders(ctx context.Context, httpc *http.Client, token, method, rawURL string, extraHeaders map[string]string) (*http.Response, error) {
	if httpc == nil {
		httpc = newKeeperHTTPClient()
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	req.Header.Set("User-Agent", UserAgent())
	req.Header.Set("Accept", types.ContentTypeJSON)
	if token != "" {
		req.Header.Set("Authorization", bearerPrefix+token)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	return httpc.Do(req)
}

// maxRespBodyBytes 校验路径响应体读取上限（1MB，纯防御：误指向大文件服务时
// 不至于整包读进内存；超限部分截断，JSON 解析自然失败转诊断）。
const maxRespBodyBytes = 1 << 20

// readBodyCapped 读取并关闭响应体（限长）；读错误吞掉转 JSON 解析失败路径
// （校验语义下两者都归「查询失败」诊断，无需区分）。
func readBodyCapped(resp *http.Response) []byte {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxRespBodyBytes+1))
	_ = resp.Body.Close()
	return b
}

// ─────────────────────────────────────────────────────────────────────────────
// 配置结构（spec R1.1 字段面）
// ─────────────────────────────────────────────────────────────────────────────

// 命令行模板占位符集（spec R1.1 裁量①定案）：{{MESSAGE}}/{{CWD}}/{{PROMPT_FILE}}
// 为必需占位符（模板中必须在场），{{CLI_SESSION_ID}} 为可选段占位符（续接回合
// 用，可缺席）。占位符名大小写敏感——模板契约按字面匹配，杜绝形态漂移。
const (
	PlaceholderMessage      = "MESSAGE"        // 消息正文
	PlaceholderCwd          = "CWD"            // 工作区路径
	PlaceholderPromptFile   = "PROMPT_FILE"    // prompt 落档路径
	PlaceholderCliSessionID = "CLI_SESSION_ID" // 续接会话 id（可选段用）
)

// requiredPlaceholders 必需占位符清单；knownPlaceholders 全量合法占位符集。
var (
	requiredPlaceholders = []string{PlaceholderMessage, PlaceholderCwd, PlaceholderPromptFile}
	knownPlaceholders    = map[string]struct{}{
		PlaceholderMessage:      {},
		PlaceholderCwd:          {},
		PlaceholderPromptFile:   {},
		PlaceholderCliSessionID: {},
	}
)

// 缺省值常量（spec R1.1：巡检间隔 30s/run 时限 2h/跨坐标并行 2/按坐标频控 12）。
const (
	DefaultIntervalSeconds   = 30
	DefaultRunTimeoutSeconds = 7200
	DefaultMaxConcurrent     = 2
	DefaultMaxRunsPerHour    = 12
)

// KeeperTarget 单条管辖坐标：身份四参（project/column/session/role）+工作区目录
// 映射（cwd=D4#9 坐标→工作区白名单锚，白名单外坐标的命中不 spawn）。
type KeeperTarget struct {
	Project string // 项目 code
	Column  string // 栏目 code
	Session string // 会话名
	Role    string // 角色：controller / executor / executor_<标识>
	Cwd     string // 工作区目录（存在性在 ValidateConfig 预检）

	// BaselineSeq 接入基线按坐标显式覆盖（R4.2）：0/缺省=自动取值（该坐标首次
	// 接管时取全局最大 seq）。
	BaselineSeq int

	// CommandTemplateOverride 坐标级命令行模板覆盖（v0.5-b4 T6 role 分流）：
	// 非空=该坐标 spawn 用此模板（占位符契约与主模板同一套校验：三必需占位符
	// +首 token 可定位）；空=回落 config 主模板（executor 坐标零感知零迁移）。
	// 收发室形态（controller 坐标轻回合）经此注入。
	CommandTemplateOverride string
}

// KeeperConfig keeper 配置实效结构（缺省补全后的形态）：LoadKeeperConfig 产出、
// ValidateConfig/ValidateAgainstServer 消费、T3/T4 主环持有。
type KeeperConfig struct {
	Targets         []KeeperTarget // 坐标清单（必填非空）
	DBPath          string         // serve SQLite 库文件路径（必填，启动预检文件必须已存在）
	Server          string         // 服务地址（必填无缺省，杜绝回落默认地址）
	Token           string         // Bearer token（必填无缺省）
	CommandTemplate string         // 执行端命令行模板（占位符注入，不硬编码品牌与路径）

	IntervalSeconds    int      // 巡检间隔秒（缺省 30）
	RunTimeoutSeconds  int      // 单回合时限秒（缺省 7200=2h）
	MaxConcurrent      int      // 跨坐标并行回合上限（缺省 2）
	MaxRunsPerHour     int      // 按坐标每小时拉起上限（缺省 12）
	EnvAllowlist       []string // spawn 子进程环境白名单（nil 缺省清单；显式空=不注入任何环境变量）
	ProviderConfigPath string   // 执行端个人 provider 配置文件路径（经 ZCODE_PERSONAL_PROVIDER_CONFIG_FILE 注入，可选）
}

// DefaultEnvAllowlist 缺省环境白名单（spec R1.1：官方 13-automation 范例 + HOME/
// USERPROFILE + ZCODE_DATA_BASE_DIR + provider 通道键 + keeper 注入三变量）。
// 返回防御性拷贝：调用方增删不得污染包级缺省清单。Windows 环境变量大小写不敏感，
// 消费侧按不敏感语义处理（去重见 normalizeEnvAllowlist）。
func DefaultEnvAllowlist() []string {
	return []string{
		// 官方 13-automation 范例的 Windows 系统变量组（小写形态照范例）。
		"path", "systemroot", "windir", "comspec", "pathext", "temp", "tmp", "tmpdir",
		// 用户目录两键（值由 spawn 侧替换为每坐标隔离目录，非透传真实用户目录）。
		"HOME", "USERPROFILE",
		// 执行端 DATA 目录（--resume 续接前提：同 DATA 目录+同 cwd）。
		"ZCODE_DATA_BASE_DIR",
		// provider 通道键（值=keeper.json provider_config_path 显式给，杜绝回落
		// 执行端用户级默认配置位）。
		"ZCODE_PERSONAL_PROVIDER_CONFIG_FILE",
		// keeper 注入三变量（回合内 AI 自跑 aiteam 五命令的连接参数定位面）。
		"AITEAM_SERVER", "AITEAM_TOKEN", "AITEAM_BIN",
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 加载（--config 显式路径由调用方给，本包只管解析与缺省补全）
// ─────────────────────────────────────────────────────────────────────────────

// rawKeeperTarget keeper.json 目标条目原始形状（JSON 面）。
type rawKeeperTarget struct {
	Project     string `json:"project"`
	Column      string `json:"column"`
	Session     string `json:"session"`
	Role        string `json:"role"`
	Cwd         string `json:"cwd"`
	BaselineSeq int    `json:"baseline_seq"` // 0/缺省=自动取值，无需指针区分

	CommandTemplateOverride string `json:"command_template_override"` // 空/缺省=回落主模板
}

// rawKeeperConfig keeper.json 原始形状：可省数值字段用指针区分「缺席」与「显式 0」
// （显式 0 经 ValidateConfig 数值面拒起，不静默变缺省——静默纠偏正是本配置面
// 要杜绝的失败形态）。
type rawKeeperConfig struct {
	Targets            []rawKeeperTarget `json:"targets"`
	DBPath             string            `json:"db_path"`
	Server             string            `json:"server"`
	Token              string            `json:"token"`
	CommandTemplate    string            `json:"command_template"`
	IntervalSeconds    *int              `json:"interval_seconds"`
	RunTimeoutSeconds  *int              `json:"run_timeout_seconds"`
	MaxConcurrent      *int              `json:"max_concurrent"`
	MaxRunsPerHour     *int              `json:"max_runs_per_hour"`
	EnvAllowlist       []string          `json:"env_allowlist"`
	ProviderConfigPath string            `json:"provider_config_path"`
}

// LoadKeeperConfig 从显式路径加载 keeper.json 并补全缺省（R1.1）：
//   - 文件不存在拒起（--config 显式路径必填，绝不静默回落缺省路径——NSSM 服务
//     账户 profile 下隐式路径会静默指错位）；
//   - 未知字段拒起（DisallowUnknownFields：字段名打错静默缺省=配置假象，快失败
//     优于静默纠偏）；
//   - 缺省补全：interval_seconds=30/run_timeout_seconds=7200/max_concurrent=2/
//     max_runs_per_hour=12/env_allowlist=缺省清单（缺席时；显式空数组保留——
//     使用者明示不注入任何环境变量）。
//
// 本函数只做解析与缺省补全，不做校验（校验=ValidateConfig/ValidateAgainstServer，
// 两段式见包注释）。
func LoadKeeperConfig(path string) (*KeeperConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("配置文件不存在: %s（--config 显式路径必填，绝不静默回落缺省路径）", path)
		}
		return nil, fmt.Errorf("读取配置文件 %s 失败: %w", path, err)
	}
	var raw rawKeeperConfig
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("解析配置文件 %s 失败: %w", path, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("解析配置文件 %s 失败: JSON 顶层存在多余内容", path)
	}
	cfg := &KeeperConfig{
		DBPath:             raw.DBPath,
		Server:             raw.Server,
		Token:              raw.Token,
		CommandTemplate:    raw.CommandTemplate,
		IntervalSeconds:    derefInt(raw.IntervalSeconds, DefaultIntervalSeconds),
		RunTimeoutSeconds:  derefInt(raw.RunTimeoutSeconds, DefaultRunTimeoutSeconds),
		MaxConcurrent:      derefInt(raw.MaxConcurrent, DefaultMaxConcurrent),
		MaxRunsPerHour:     derefInt(raw.MaxRunsPerHour, DefaultMaxRunsPerHour),
		ProviderConfigPath: raw.ProviderConfigPath,
	}
	for _, rt := range raw.Targets {
		cfg.Targets = append(cfg.Targets, KeeperTarget{
			Project: rt.Project, Column: rt.Column, Session: rt.Session,
			Role: rt.Role, Cwd: rt.Cwd, BaselineSeq: rt.BaselineSeq,
			CommandTemplateOverride: rt.CommandTemplateOverride,
		})
	}
	if raw.EnvAllowlist == nil {
		cfg.EnvAllowlist = DefaultEnvAllowlist()
	} else {
		cfg.EnvAllowlist = normalizeEnvAllowlist(raw.EnvAllowlist)
	}
	return cfg, nil
}

// derefInt 指针缺席回落缺省值。
func derefInt(p *int, def int) int {
	if p != nil {
		return *p
	}
	return def
}

// normalizeEnvAllowlist 白名单去重：Windows 环境变量大小写不敏感，按小写键去重、
// 保留首次出现的形态与顺序。
func normalizeEnvAllowlist(list []string) []string {
	seen := make(map[string]struct{}, len(list))
	out := make([]string, 0, len(list))
	for _, name := range list {
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, name)
	}
	return out
}

// ─────────────────────────────────────────────────────────────────────────────
// 校验（spec R1.3/AC1：启动即校验、失败即拒起+诊断指认具体字段）
// ─────────────────────────────────────────────────────────────────────────────

var (
	// envNameRe 合法环境变量名形态（R1.1 白名单条目格式）。
	envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// executorRoleRe executor_<标识> 形态（R1.3 role 规约；标识非空、限字母数字
	// 下划线连字符——比服务端前缀轻校验略严：服务端放行空标识 executor_，keeper
	// 管辖坐标一律要求显式标识，避免哨兵/日志面出现无主角色名）。
	executorRoleRe = regexp.MustCompile(`^executor_[A-Za-z0-9_-]+$`)
	// placeholderRe 模板占位符抽取（{{名称}} 形态，名称不含花括号）。
	placeholderRe = regexp.MustCompile(`\{\{([^{}]+)\}\}`)
)

// configError 聚合诊断错误：一次报全全部校验失败项（不 fail-first——用户改一轮
// 就能过，而非逐轮试错），逐条指认具体字段。
type configError struct {
	diags []string
}

func (e *configError) Error() string {
	return fmt.Sprintf("keeper 配置校验失败（%d 项）:\n  ", len(e.diags)) + strings.Join(e.diags, "\n  ")
}

// diagList 聚合诊断收集器（零值可用）。
type diagList []string

func (d *diagList) addf(format string, args ...any) {
	*d = append(*d, fmt.Sprintf(format, args...))
}

// err 有失败项时包装为 *configError，全过返回 nil。
func (d *diagList) err() error {
	if len(*d) == 0 {
		return nil
	}
	return &configError{diags: []string(*d)}
}

// errf 单诊断便捷路径（收集一条并直接返回错误）。
func (d *diagList) errf(format string, args ...any) error {
	d.addf(format, args...)
	return d.err()
}

// ValidateConfig 本地校验段（纯本地零 HTTP）：坐标清单非空/每坐标 cwd 目录存在性/
// 模板占位符完整性/模板首 token 可定位性/环境白名单条目格式/role 形态合法/坐标去重
// 七项 + db_path 库文件存在性预检（store.Open 对不存在路径会静默创建空库并迁移建
// 全表——不预检会把「路径打错」静默变成「跑在一个空库上」，口径同 backup --db 先例）
// + server/token 必填与服务地址形态 + 可省数值字段正性。失败返回聚合诊断
// （*configError）。
func ValidateConfig(cfg *KeeperConfig) error {
	if cfg == nil {
		return (&diagList{}).errf("配置为空（cfg=nil）")
	}
	d := diagList{}

	// ① 坐标清单非空。
	if len(cfg.Targets) == 0 {
		d.addf("targets: 坐标清单为空（至少需要一条坐标）")
	}

	// db_path 预检：必填+文件必须已存在+不能是目录。
	if cfg.DBPath == "" {
		d.addf("db_path: 必填字段缺失")
	} else if fi, err := os.Stat(cfg.DBPath); err != nil {
		d.addf("db_path: 库文件不存在: %s（store.Open 会静默创建空库——路径打错会变成跑在空库上，拒起）", cfg.DBPath)
	} else if fi.IsDir() {
		d.addf("db_path: 路径不是库文件（是目录）: %s", cfg.DBPath)
	}

	// server 必填+形态（http/https 绝对地址——缺协议写法尽早报错，不留到请求期
	// 以不可达假象掩盖配置笔误；无缺省=杜绝回落默认地址的路径）。
	if cfg.Server == "" {
		d.addf("server: 必填字段缺失（无缺省，杜绝回落默认地址）")
	} else if u, err := url.Parse(cfg.Server); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		d.addf("server: 服务地址无效: %q（需形如 http://127.0.0.1:8310）", cfg.Server)
	}

	// token 必填（必填无缺省，缺任一拒起）。
	if cfg.Token == "" {
		d.addf("token: 必填字段缺失（无缺省）")
	}

	// 可省数值字段正性（缺省已在 Load 补全；直构调用方给 0/负数=非法，显式指认）。
	if cfg.IntervalSeconds <= 0 {
		d.addf("interval_seconds: 必须为正整数，当前 %d", cfg.IntervalSeconds)
	}
	if cfg.RunTimeoutSeconds <= 0 {
		d.addf("run_timeout_seconds: 必须为正整数，当前 %d", cfg.RunTimeoutSeconds)
	}
	if cfg.MaxConcurrent <= 0 {
		d.addf("max_concurrent: 必须为正整数，当前 %d", cfg.MaxConcurrent)
	}
	if cfg.MaxRunsPerHour <= 0 {
		d.addf("max_runs_per_hour: 必须为正整数，当前 %d", cfg.MaxRunsPerHour)
	}

	// ②⑤⑥ 逐坐标：cwd 目录存在性/role 形态/基线非负/坐标去重（四元组唯一）。
	seen := make(map[string]int, len(cfg.Targets))
	for i, t := range cfg.Targets {
		if t.Cwd == "" {
			d.addf("targets[%d].cwd: 工作区目录为空", i)
		} else if fi, err := os.Stat(t.Cwd); err != nil {
			d.addf("targets[%d].cwd: 目录不存在: %s", i, t.Cwd)
		} else if !fi.IsDir() {
			d.addf("targets[%d].cwd: 路径不是目录: %s", i, t.Cwd)
		}
		if !validRole(t.Role) {
			d.addf("targets[%d].role: role 形态非法: %q（合法：controller / executor / executor_<标识>）", i, t.Role)
		}
		if t.BaselineSeq < 0 {
			d.addf("targets[%d].baseline_seq: 不能为负，当前 %d（0/缺省=自动取值）", i, t.BaselineSeq)
		}
		// 坐标级 override 模板（v0.5-b4 T6 role 分流）：非空时占位符契约+首 token
		// 可定位性同主模板口径逐坐标校验（笔误静默放行=命中期才 failed 终态事件
		// 丢失，同 P2-6 理由）；空=零校验负担（回落主模板）。
		if t.CommandTemplateOverride != "" {
			for _, diag := range checkCommandTemplate("targets["+strconv.Itoa(i)+"].command_template_override", t.CommandTemplateOverride) {
				d.addf("%s", diag)
			}
			if exe := firstTemplateToken(t.CommandTemplateOverride); exe == "" {
				d.addf("targets[%d].command_template_override: 模板为空（无首 token 可执行文件可定位）", i)
			} else if _, err := exec.LookPath(exe); err != nil {
				d.addf("targets[%d].command_template_override: 首 token 可执行文件不可定位: %s（%v——模板按空白拆分，各 token 不能含空格）", i, exe, err)
			}
		}
		key := t.Project + "\x00" + t.Column + "\x00" + t.Session + "\x00" + t.Role
		if first, dup := seen[key]; dup {
			d.addf("targets[%d]: 坐标重复（project=%q column=%q session=%q role=%q，与 targets[%d] 重复）",
				i, t.Project, t.Column, t.Session, t.Role, first)
		} else {
			seen[key] = i
		}
	}

	// ③ 模板占位符完整性。
	d = append(d, checkCommandTemplate("command_template", cfg.CommandTemplate)...)

	// ③' 模板首 token 可定位性预检（P2-6：R1「启动即校验、失败即拒起」补齐执行端
	//    面——首 token 定位不到时若放行，keeper 正常启动，每次命中才失败成
	//    failed(可执行文件不存在) 且 failed 终态事件就此丢失；LookPath 兼容 PATH
	//    形态命令名，语义同 spawn 面起跑前预检（executeRun ③），此处提前到配置期。
	//    模板按空白拆分（instantiateTemplate strings.Fields 先于替换），故各 token
	//    不能含空格——执行端路径含空格须改用无空格的启动器，诊断句内提示）。
	if exe := firstTemplateToken(cfg.CommandTemplate); exe == "" {
		d.addf("command_template: 模板为空（无首 token 可执行文件可定位）")
	} else if _, err := exec.LookPath(exe); err != nil {
		d.addf("command_template: 首 token 可执行文件不可定位: %s（%v——模板按空白拆分，各 token 不能含空格；执行端路径含空格需用无空格的启动器）", exe, err)
	}

	// ④ 环境白名单条目格式（大小写不敏感语境下正则本身已两向兼容）。
	for j, name := range cfg.EnvAllowlist {
		if !envNameRe.MatchString(name) {
			d.addf("env_allowlist[%d]: 非法环境变量名: %q（需 ^[A-Za-z_][A-Za-z0-9_]*$）", j, name)
		}
	}

	return d.err()
}

// validRole role 规约判定：controller 单值 / executor 裸值 / executor_<标识>
// （标识非空，见 executorRoleRe 注释）。
func validRole(role string) bool {
	return role == "controller" || role == "executor" || executorRoleRe.MatchString(role)
}

// checkCommandTemplate 模板占位符校验（field=诊断字段名前缀，主模板与坐标级
// override 同套契约）：出现的占位符必须属于已知集（未知占位符
// 拒起——模板笔误会静默注入空串）；{{MESSAGE}}/{{CWD}}/{{PROMPT_FILE}} 三必需
// 占位符必须在场（{{CLI_SESSION_ID}} 可缺席）；残余 "{{"=未闭合花括号拒起
// （畸形段会原样进 spawn 参数）。
func checkCommandTemplate(field, tpl string) []string {
	var diags []string
	var unknown []string
	for _, m := range placeholderRe.FindAllStringSubmatch(tpl, -1) {
		if _, ok := knownPlaceholders[m[1]]; !ok {
			unknown = append(unknown, "{{"+m[1]+"}}")
		}
	}
	if len(unknown) > 0 {
		diags = append(diags, fmt.Sprintf(
			"%s: 未知占位符 %s（合法占位符集：{{MESSAGE}}/{{CWD}}/{{PROMPT_FILE}}/{{CLI_SESSION_ID}}）",
			field, strings.Join(unknown, "、")))
	}
	var missing []string
	for _, req := range requiredPlaceholders {
		if !strings.Contains(tpl, "{{"+req+"}}") {
			missing = append(missing, "{{"+req+"}}")
		}
	}
	if len(missing) > 0 {
		diags = append(diags, fmt.Sprintf(
			"%s: 缺少必需占位符 %s（{{CLI_SESSION_ID}} 可选缺席）",
			field, strings.Join(missing, "、")))
	}
	if strings.Contains(placeholderRe.ReplaceAllString(tpl, ""), "{{") {
		diags = append(diags, field+": 存在未闭合的占位符花括号（如 \"{{MESSAGE\"）")
	}
	return diags
}

// ValidateAgainstServer 服务端校验段（HTTP）：①探活（GET /api/v1/ping 任意 2xx=
// 存活，探活失败即返回不再查栏目——不可达时逐项目查询只会复制同样噪声）；②项目与
// 栏目实存（逐唯一项目 GET /api/v1/projects/{code}/columns，以返回栏目清单核每坐标
// column 成员；同项目多坐标合并为一次查询）。失败返回聚合诊断。httpc 传 nil 用
// 缺省客户端；测试经 httptest 桩注入 srv.Client()。
// v0.6.1 服务化批：签名与诊断句原文零变化（前台红线）；服务形态重试窗经
// validateAgainstServerImpl 的不可达分类消费（servicegate.go，候裁 e）。
func ValidateAgainstServer(cfg *KeeperConfig, httpc *http.Client) error {
	_, err := validateAgainstServerImpl(context.Background(), cfg, httpc)
	return err
}

// validateAgainstServerImpl ValidateAgainstServer 的内实现（ctx 参数化+网络层不可达
// 分类——服务形态启动重试窗的唯一重试类判定面）：unreachable=true=请求未获 HTTP
// 应答（连接拒绝/DNS/超时）；false=HTTP 层明确应答或本地构造失败（配置错类）。
// 诊断句原文与前台单次语义逐字节不变（ValidateAgainstServer 薄壳保签名）。
func validateAgainstServerImpl(ctx context.Context, cfg *KeeperConfig, httpc *http.Client) (unreachable bool, err error) {
	if cfg == nil {
		return false, (&diagList{}).errf("配置为空（cfg=nil）")
	}
	if httpc == nil {
		httpc = newKeeperHTTPClient()
	}
	base := strings.TrimSuffix(cfg.Server, "/")

	// ⑦ 探活。
	resp, err := doRequest(ctx, httpc, cfg.Token, http.MethodGet, base+"/api/v1/ping")
	if err != nil {
		return true, (&diagList{}).errf("server: 服务端探活失败: %v（server=%s）", err, cfg.Server)
	}
	body := readBodyCapped(resp)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return false, (&diagList{}).errf("server: 服务端探活失败（HTTP %d，server=%s）: %s",
			resp.StatusCode, cfg.Server, truncateDiag(string(body)))
	}

	// ⑧ 项目与栏目实存：逐坐标一次查询（保持坐标清单序）。请求必带该坐标自己的
	//    身份四头 X-Aiteam-Project/Column/Session/Role（b1-T6 实机回写：真实 serve
	//    心跳中间件对本端点强制四头，缺任一=400 missing_header——T1 桩校验无中间件
	//    未暴露，实机首跑即拒起；身份头=坐标四参，语义自洽）。
	d := diagList{}
	unreachableCols := false
	for i, t := range cfg.Targets {
		api := base + "/api/v1/projects/" + url.PathEscape(t.Project) + "/columns"
		resp, err := doRequestHeaders(ctx, httpc, cfg.Token, http.MethodGet, api, identityHeaders(t))
		if err != nil {
			d.addf("targets[%d].project: 服务端栏目查询失败: %v（project=%q）", i, err, t.Project)
			unreachableCols = true // 网络层不可达类（HTTP 未应答）——重试窗分类面
			continue
		}
		body := readBodyCapped(resp)
		if resp.StatusCode == http.StatusNotFound {
			var er struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			_ = json.Unmarshal(body, &er)
			if er.Error.Code == types.CodeProjectNotFound {
				d.addf("targets[%d].project: 服务端项目不存在: %q", i, t.Project)
			} else {
				d.addf("targets[%d].project: 服务端栏目查询失败（HTTP 404 code=%s）: %s",
					i, er.Error.Code, truncateDiag(er.Error.Message))
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			d.addf("targets[%d].project: 服务端栏目查询失败（HTTP %d）: %s",
				i, resp.StatusCode, truncateDiag(string(body)))
			continue
		}
		var list struct {
			Data struct {
				Columns []struct {
					Code string `json:"code"`
				} `json:"columns"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &list); err != nil {
			d.addf("targets[%d].project: 服务端栏目清单解析失败（project=%q）: %v", i, t.Project, err)
			continue
		}
		cols := make(map[string]struct{}, len(list.Data.Columns))
		for _, c := range list.Data.Columns {
			cols[c.Code] = struct{}{}
		}
		if _, ok := cols[t.Column]; !ok {
			d.addf("targets[%d].column: 服务端栏目不存在: %q（project=%q）", i, t.Column, t.Project)
		}
	}
	return unreachableCols, d.err()
}

// truncateDiag 诊断内嵌响应片段截断（200 字节上限，截断点回退到 rune 起始字节，
// 防把多字节中文切碎成非法 UTF-8——同 client 层口径）。
func truncateDiag(s string) string {
	const limit = 200
	if len(s) <= limit {
		return s
	}
	n := limit
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
