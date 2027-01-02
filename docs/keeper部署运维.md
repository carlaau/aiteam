# keeper 部署运维（无人值守执行端专册）

> 本册定位：keeper 无人值守执行端的部署与运维专册——keeper.json 配置字段全集、Windows 原生服务部署（v0.6.1 起 SCM 原生动词，NSSM 包装层已退役）、编排纪律、与原哨兵功能的共存迁移、keeper 面常见问题。
> 导航：[返回 README](../README.md) ｜ 相邻册：[安装配置（人类一步步配置手册）](安装配置.md) ｜ [接入指南（多机多客户端接入详解）](接入指南.md)

## 一、keeper 是什么

keeper = **无人值守执行端编排器**（OS 常驻进程，命令族表 `keeper` 行）：对 keeper.json 清单内坐标**代挂哨兵**，并按消息命中**拉起 headless AI 回合**（回合内 AI 以 `.agents/skills/online-executor/SKILL.md` 为契约履职），外加巡检自愈。它解决的问题是：已接入的坐标不再需要人开着 AI 窗口挂哨兵值守——消息来了 keeper 自动拉起一个回合处理并回执，全程无人值守。

- 启动形态：`aiteam keeper --config <keeper.json 绝对路径>`（`--config` 显式路径**必填**，无隐式缺省落点——服务账户 profile 下隐式路径会静默指错位，keeper 对缺配置文件直接拒起）；实况参数以 `aiteam keeper --help` 为准。
- 长期部署：经 OS 服务托管常驻（Windows 用本册 §三 原生动词 `aiteam keeper install-service`；服务名惯例 `aiteam-keeper`，与 serve 的 `aiteam` 服务同前缀可区分）。
- 机制详解与总述见 [README 命令族速查表 keeper 行](../README.md#命令族速查按场景)。

## 二、keeper.json 配置字段全集

字段面以 `internal/keeper/config.go` 校验逻辑为准（本节逐字段对照核写）；路径字段一律**绝对路径**——服务账户 profile 下相对路径与 `~` 解析不可靠。

### 最小配置样例

```json
{
  "_doc": "keeper 最小配置样例；targets/db_path/server/token/command_template 必填，数值字段缺省=巡检 30s/单回合 2h/跨坐标并行 2/按坐标频控 12 次·h",
  "server": "http://127.0.0.1:8310",
  "token": "<token 值>",
  "db_path": "<serve 库文件绝对路径，如 /opt/aiteam/db/aiteam.db>",
  "command_template": "<执行端命令行模板，含 {{MESSAGE}}/{{CWD}}/{{PROMPT_FILE}} 必需占位符（{{CLI_SESSION_ID}} 可选段续接用）>",
  "provider_config_path": "<执行端 provider 配置文件绝对路径，可选；含密钥不入仓>",
  "targets": [
    { "project": "<项目code>", "column": "<栏目code>", "session": "<会话名>", "role": "<角色>", "cwd": "<工作区绝对路径>" }
  ]
}
```

### 顶层字段表

| 字段 | 必填 | 缺省 | 校验规则（对照 config.go） |
|---|---|---|---|
| `targets` | 是 | — | 坐标清单，**非空**（空清单拒起）；每条字段见下表；坐标四元组（project+column+session+role）全库内**去重**（重复拒起） |
| `server` | 是 | **无缺省** | serve 服务地址，须 http/https 绝对地址形态（形如 `http://127.0.0.1:8310`；缺协议等无效形态启动即拒起——杜绝回落默认地址） |
| `token` | 是 | **无缺省** | serve 的 Bearer token（与 serve 侧 `aiteam-config.json` 的 token 一致） |
| `db_path` | 是 | — | serve 的 SQLite 库文件**绝对路径**；启动预检文件必须**已存在**且不是目录（store.Open 对不存在路径会静默创建空库——路径打错会变成跑在空库上，故预检拒起） |
| `command_template` | 是 | — | 执行端命令行模板；`{{MESSAGE}}` / `{{CWD}}` / `{{PROMPT_FILE}}` 三个必需占位符必须在场（缺任一拒起），`{{CLI_SESSION_ID}}` 可选（续接回合用）；出现未知占位符拒起；存在未闭合的 `{{` 括号拒起。**模板按空白拆分，各 token 不能含空格**——执行端路径含空格需用无空格的启动器；启动即校验首 token 可定位性（PATH 探测，定位不到拒起） |
| `interval_seconds` | 否 | 30 | 巡检间隔秒；须正整数（显式 0/负数拒起——不静默回落缺省） |
| `run_timeout_seconds` | 否 | 7200 | 单回合时限秒（7200=2h），到时杀回合进程树；须正整数 |
| `max_concurrent` | 否 | 2 | 跨坐标并行回合上限；须正整数（同坐标强制串行，并行只发生在不同坐标间） |
| `max_runs_per_hour` | 否 | 12 | 按坐标每小时拉起上限（频控闸）；须正整数 |
| `env_allowlist` | 否 | 内建清单（见下） | spawn 子进程环境白名单。**缺省=内建 16 键清单**；给显式清单=只注入清单内变量；**显式空数组 `[]`=零注入（实测该形态执行端无法启动——Node 初始化 CSPRNG 依赖系统环境变量），仅限安全审计/零泄漏校验专用，常规部署用缺省（全量继承）或显式清单**；条目须匹配 `^[A-Za-z_][A-Za-z0-9_]*$`；Windows 下变量名大小写不敏感，重复条目按小写键去重 |
| `provider_config_path` | 否 | — | 执行端个人 provider 配置文件**绝对路径**（含密钥不入仓），经 `ZCODE_PERSONAL_PROVIDER_CONFIG_FILE` 注入回合环境——给了就杜绝回合回落执行端用户级默认配置位 |

`env_allowlist` 缺省内建清单（16 键）：`path` / `systemroot` / `windir` / `comspec` / `pathext` / `temp` / `tmp` / `tmpdir`（Windows 系统变量组）+ `HOME` / `USERPROFILE`（用户目录两键，值替换为每坐标隔离目录）+ `ZCODE_DATA_BASE_DIR`（续接前提：同 DATA 目录+同 cwd）+ `ZCODE_PERSONAL_PROVIDER_CONFIG_FILE`（provider 通道键）+ `AITEAM_SERVER` / `AITEAM_TOKEN` / `AITEAM_BIN`（keeper 注入三变量——回合内 AI 自跑 aiteam 五命令的连接参数定位面）。

### targets 每条坐标字段

| 字段 | 必填 | 校验规则 |
|---|---|---|
| `project` / `column` / `session` / `role` | 是 | 坐标身份四参；`role` 须为 `controller` / `executor` / `executor_<标识>`（标识限字母数字下划线连字符且非空——比服务端前缀校验略严，避免哨兵/日志面出现无主角色名）；另经服务端校验项目与栏目实存 |
| `cwd` | 是 | 该坐标工作区**绝对路径**；启动预检目录必须已存在且是目录；`cwd` 即坐标→工作区白名单锚——**白名单外坐标的消息命中不拉起回合** |
| `baseline_seq` | 否 | 接入基线按坐标显式覆盖；0/缺省=自动取值（该坐标首次接管时取全局最大 seq，此前的历史消息不触发回合）；不能为负 |
| `command_template_override` | 否 | 坐标级命令行模板覆盖（v0.5-b4 起，role 分流）：非空=该坐标 spawn 用此模板，空/缺省=回落 config 级主模板（executor 坐标零感知）；占位符契约与主模板同套校验（三必需+首 token 可定位）；**v0.5.0 安装件不认此字段（加载即拒起），生产注入=v0.5.1 热换后**，用法与收发室形态见 §七 |

### 加载与校验面（快失败，不静默纠偏）

- **`--config` 显式路径必填**：配置文件不存在直接拒起，绝不静默回落缺省路径（NSSM 服务账户 profile 下隐式路径会静默指错位）。
- **未知字段拒起**：keeper.json 里出现上表之外的键即拒起（字段名打错静默缺省=配置假象，快失败优于静默纠偏）；JSON 顶层多余内容同样拒起。
- **校验两段式**，最终启动校验=两段串联：① `ValidateConfig` 本地段（零 HTTP）：坐标清单非空 / 逐坐标 cwd 存在性与 role 形态与坐标去重与 baseline 非负 / 模板占位符完整+首 token 可定位 / 环境白名单条目格式 / db_path 库文件预检 / server 形态与 token 必填 / 数值字段正性；② `ValidateAgainstServer` 服务端段（HTTP）：探活 ping + 逐坐标项目与栏目实存核验。失败一次报全全部问题项（不逐轮试错），逐条指认具体字段。

## 三、服务部署（Windows 原生 SCM——v0.6.1 起）

`aiteam keeper` 随终端存活——长期部署注册为 OS 常驻服务。**v0.6.1 起 keeper 服务化退役 NSSM 包装层，走 aiteam 原生动词**（与 serve 先例同形；安装/卸载/重启均需管理员令牌 UAC——**部署方在环项**）：

| 动作 | 命令（管理员终端） |
|---|---|
| 安装 | `aiteam keeper install-service --name <服务名> --config <keeper.json 绝对路径> [--user <域\账户> --password <密码>] [--force]` |
| 卸载 | `aiteam keeper uninstall-service --name <服务名> [--config <keeper.json 绝对路径>]` |
| 重启 | `net stop <服务名>` → `net start <服务名>`（或先 uninstall 再 install） |

参数口径：

- `--name` **必填无缺省**（缺省名=生产名 `aiteam-keeper`，迁移窗口漏传即触生产——安装动线恒显式传名）；**演练/E2E 一律传演练专用名**（前缀 `aiteam-selftest-keeper-`），不与生产名冲突。
- `--config` **必填+安装期绝对化+存在性校验**（binPath 固化绝对路径——服务进程工作目录=System32，相对值落错位）。
- `--user`/`--password` 服务运行账户（缺省 LocalSystem）；`--force` 已装时重装（对 NSSM 托管服务一律拒绝——见下辨 NSSM 句）。

服务形态行为面（v0.6.1 新增，仅 `--service` 形态生效，前台零变化）：

- **日志落点**：`keeper.json 同目录 keeper-service.log`（追加写+10MB 在役轮转——与 NSSM 时代同目录同名，排障路径零变化）；启动诊断（拒起校验/锁/开库）双写同落点，落点不可用降级 stderr 不阻启动。
- **路径拒闸**：`db_path`/`targets[].cwd` 相对值**服务形态启动即拒**（诊断句点名 System32）——NSSM AppDirectory 工作目录兜底已随包装层退役，相对路径在原生形态=静默落错位。
- **启动重试窗**：服务形态启动 15s 窗内对 serve 网络不可达退避重试（开机启动序——serve 与 keeper 两自启服务并发起跑的竞态面），超窗判配置错停 STOPPED；前台单次校验零变化。
- **停机面**：`net stop`→SCM StopPending（排空上限 15s 内收敛：在途回合杀树迁 queued+代挂哨兵树收）→STOPPED 退 0；**停机=硬终止代挂哨兵、不发注销**——哨兵行按残值窗 15s 失活成死行（既有设计），**15s 内快速重启后首 tick 查岗判死 --force 接管+一条 important 通报（1h 窗去重）属预期行为**，勿当异常工单。

退出码→恢复策略映射表（SCM 侧去向——判别排障先看此表）：

| keeper 退出形态 | 退出码（svc 专用码） | 原生去向 |
|---|---|---|
| 收到停机请求优雅停机 | 0 | 不恢复（STOPPED/0——E2E 负断言面） |
| 启动拒起：--config 缺失/加载失败/校验失败/重试窗耗尽 serve 不可达 | 2 | 有意保留可见停态（SERVICE_EXIT_CODE=2，WIN32_EXIT_CODE=1066 形态；诊断看 keeper-service.log） |
| 启动失败：锁被占/开库失败/启动回收失败；主环运行错 | 1 | 有意收敛可见停态（不重启循环；写明非回归差异——NSSM 缺省对非 2 退码会重启，原生不自愈=有意差异） |
| 进程被强杀/崩溃 | —（SCM 侧） | RecoveryAction 递增重启：**首失败档 5s→1min→5min**（计数重置期 1 天）——强杀自愈 20s 内 RUNNING（首档断言窗） |

幂等与辨 NSSM（迁移窗口纪律）：

- install 对已装**原生**服务：提示已装退 0；`--force` 重装。对 **NSSM 托管**服务（ImagePath 非本 exe+`--service` 形态）：**拒绝执行+明示迁移三步**——①停旧服务（`net stop aiteam-keeper`）②移除 NSSM 注册（`nssm remove aiteam-keeper confirm`）③重跑 install。**生产迁移禁 `--force` 捷径**（M-48 ② STOP_PENDING 撞车在案）。
- uninstall 辨 NSSM 同拒（迁移窗口裸跑不得触碰生产 NSSM 服务）；运行中原生服务=**自动优雅停机+停机前告知句**（在途回合迁 queued、代挂哨兵全部终止）后标记删除；`--config` 给了可打印逐坐标 keeper-managed.json 残留提醒清单（**只打印不删**——残留会让 AI 窗按判定表误读「已管辖→零哨兵动作」而坐标失守，删除须人工核对执行）。

### 部署前提五项（逐项核对）

1. **范围**：原生动词覆盖 Windows SCM 形态；systemd/launchd 等 OS 形态候后续迭代——服务参数同理（`keeper --config <绝对路径>`），可手工照搬 [安装配置 §8](安装配置.md#8-服务自启开机常驻可选) 的 serve 先例。
2. **服务运行账户**：缺省 LocalSystem——keeper.json 与工作区路径读权限按实际部署账户核对；**部署风险**：keeper 拉起的无人值守回合为 yolo 档 AI，缺省 LocalSystem 等于让自动执行的 AI 以 SYSTEM 权限落机器，生产建议换专用最小权限账户（`--user <域\账户> --password <密码>`）。
3. **路径全绝对化**：`--config` 必须显式绝对路径（keeper 自身拒起隐式路径；服务形态另有 db_path/cwd 相对拒闸双保险）。
4. **执行端依赖**：headless 回合依赖 node 在 PATH + provider 配置文件路径（`provider_config_path` 显式绝对路径，含密钥不入仓）；**服务账户的 PATH 与交互账户不同**（命令模板首 token 的 PATH 风险既有口径）——部署后先以演练配置单回合验证执行端可达再上生产。
5. **部署安全口径（分形态）**：**单机部署**=serve 监听强制回环（`aiteam-config.json` 的 `listen` 改 `127.0.0.1:8310`）+token 开启；**多机团队形态**=回环不可用，**token 强制开启+网络隔离指引**（防火墙把 8310 端口限制在可信网段）——keeper 的回合由消息命中拉起，serve 不开 token 且全网监听时，任何可达的发送方都能触发 keeper 拉起 AI 回合（无人值守 yolo 回合面），务必按形态收紧。

### 服务级自愈演练指引（部署方在环项）

真实装/卸/重启三动作需 UAC 提权，属**部署方在环项**——上生产前按序演练一遍（scripts/acceptance/keeper-native-service-e2e.sh 为同序五幕自检脚本，候提权执行）：

1. **演练隔离三绑定**：演练配置的 server（temp serve 随机高端口，禁生产 8310）/db_path/坐标一律指向 temp 演练环境（勿绑生产库）；坐标用演练专用身份（禁用生产真实身份）；工作区=带独立 `.aiteam/cli.json` 指 temp 的临时目录。
2. **装**：以演练专用服务名跑 install-service，确认服务 RUNNING、keeper-service.log 无校验诊断。
3. **单回合验证**：向演练坐标发一条消息，确认 keeper 拉起回合、回执落库、回合退出（执行端可达性验证——服务账户 PATH 与交互账户不同，此步必做）。
4. **自愈**：`net stop`/`net start` 或强杀 keeper 进程（**只按自记录 PID**——禁 /IM 禁 /T）后重启，确认 RecoveryAction 递增拉起（首失败档 5s）、启动回收三步序（清扫遗留进程树→running 回合迁 queued→进巡检）与断电自愈形态正常。
5. **卸**：跑 uninstall-service（给 `--config` 可获逐坐标 keeper-managed.json 声明文件残留提醒清单——只打印提醒不自动删，删除须人工核对执行）。

### NSSM→原生托管能力对账表（沉淀固定节——下次退役承载照表过）

> v0.6.1 keeper 服务化（NSSM 退役第二件）的逐项对账沉淀。**固定节**：下次退役任何承载层时照本表形态逐行过——「包装层替进程做的事必须逐项有人接」，缺一行=退役不完整（spec-review P2-3 判据）。

| NSSM 侧能力 | NSSM 落点 | 原生现状（v0.6.1 落地） | 处置 |
|---|---|---|---|
| 管理员令牌预检 | install.ps1:76-82 | 运行期报错句「须管理员权限」（mgr.Connect 拒绝透传） | 一致 |
| BinPath/ConfigPath 强制绝对化 | install.ps1:101-117 | install-service `--config` 必填+filepath.Abs 绝对化+存在性校验 | 已接手 |
| AppDirectory=keeper.json 目录 | install.ps1:18-19、:137 | 无等价（服务进程工作目录=System32）——服务形态相对路径拒闸兜底 | 已接手（拒闸形态，os.Chdir 备案否决） |
| 日志落盘 keeper-service.log | install.ps1:20-21、:142-151 | keeper.json 同目录追加写+启动诊断双写；落点不可用降级 stderr 不阻启动 | 已接手 |
| 在役日志轮转 AppRotateOnline | install.ps1:22-24、:153-159 | 10MB 大小阈值简单轮转（AppRotateBytes 同量级） | 已接手 |
| AppExit 2 Exit（配置错=可见停态） | install.ps1:25-28、:161-167 | svc 专用码 2=干净停机不自愈（行为等价，判别句 SERVICE_EXIT_CODE=2/1066） | 已接手 |
| 崩溃自愈缺省 Restart（指数节流） | NSSM 缺省 | RecoveryAction 递增 5s/1min/5min+ResetPeriod 86400s | 已接手 |
| 服务名缺省 aiteam-keeper、演练专用名纪律 | install.ps1:12-13 | `--name` 必填无缺省（缺省名=生产名漏传即触生产）——演练前缀 aiteam-selftest-keeper- 硬纪律 | 更严格 |
| 幂等语义：服务已存在=报错退出 1 | install.ps1:119-123 | 已装提示退 0 / --force 重装 + 辨 NSSM（ImagePath 判）拒绝迁移窗口误触 | 语义更宽+迁移闸 |
| 卸载 -ConfigPath 声明文件残留提醒清单 | uninstall.ps1:13-17、:74-105 | uninstall-service 可选 `--config` 打印同一清单（只打印不删） | 已接手 |
| restart 脚本（stop 容忍未运行+start） | restart.ps1 全文 | 服务名 `net stop` / `net start` | 运维一句 |
| 账户面（缺省 LocalSystem、ObjectName 专用账户）与 PATH 风险句 | install.ps1:39-49 | `--user`/`--password` 透传 CreateService；PATH 风险=部署前提④ | 已接手 |
| 安装成功回显日志路径与排障入口 | install.ps1:172-175 | 安装成功句回显固化 binPath 与日志落点 | 已接手 |

旧链清退盘点（P1-6 触点清单——v0.6.1 批处置留痕）：三 ps1 脚本=**头注退役标注保留**（保留理由=失败回滚动线依赖——原生安装失败时按脚本回滚 NSSM 形态，删除候清理族）；onboarding 模板与实况件两行、安装配置/README/接入指南 NSSM 口径行=改原生形态；生产 NSSM 服务本体=迁移窗口按迁移三步处置（先 serve 后 keeper 升级序；迁移前先 `sc qc aiteam-keeper` 读现役 ObjectName〔迁移后无处可读〕）。

## 四、编排纪律四条

keeper 作为无人值守编排器，行为面冻结四条纪律（权威出处：`internal/keeper/loop.go` 挂载策略与 v0.5 b1/b2 冻结 spec）：

1. **不顶替 + 退让**：keeper 对清单内坐标只在**无活哨兵**时才 spawn 代挂哨兵——已有 AI 自挂哨兵在岗时不接管不顶替（「不顶替」）；与既有哨兵/回合冲突时 keeper 退让（代挂禁 `--force`，被顶替方 poll 404 退位语义不受破坏）。keeper **永不顶替既有哨兵**。重连窗内（行 dead）的原哨兵对 keeper 视同不在岗，非 force 补挂即死行换代，原进程重连后退 4 让位（M-67 甲案）。
2. **电平触发、tick 级探测**：watch 命中=电平触发（非边沿即时补挂）——任何非新事件结束不即时补挂，等下一轮 tick 巡检（缺省 30s）统一探测与补挂；同坐标强制串行（单 goroutine 逐坐标巡检+同坐标至多一个在途子哨兵）。
3. **管辖判定五态（含降级兜底）**（单一权威输入=工作区 `.aiteam/keeper-managed.json` 只读声明文件，由 keeper 巡检对管辖坐标落位，**数组形态：同 cwd 多坐标合并为一个声明行数组，每 tick 全量重写**（v0.5-b4 数组化）；AI 只认声明文件——不读 keeper.json 内部清单、不凭 status 观察判定）：

   | 判定输入（`.aiteam/keeper-managed.json`） | 判定 | AI 侧行为 |
   |---|---|---|
   | 文件在位可读，且声明数组中存在四参全等行（单对象旧文件按单行数组认读——过渡兼容），且该行 keeper_pid 验活存活（Windows 口径：`tasklist //FI "PID eq <pid>"` 能列出该进程） | 已管辖 | 零哨兵动作（禁挂/禁 `--force`/禁杀）；按 keeper 回合形态履职 |
   | 文件在位可读，声明数组中存在四参全等行，但该行 keeper_pid 验活失败（`tasklist //FI "PID eq <pid>"` 无该进程——keeper 进程已死） | 未管辖（降级兜底） | 按「哨兵与值守纪律」既有条款自挂哨兵接回消息线（代挂承诺已失效勿干等）；keeper 复活后见活哨兵零动作不顶替，值守归 AI 继续承担（两态自动切换的降级侧） |
   | 文件在位可读，自身坐标不在清单（声明数组中无四参全等行） | 未管辖 | 按哨兵纪律既有条款自挂履职（过渡期旧纪律通道完整保留） |
   | 文件缺失 | 未管辖（常态） | 照既有条款履职（含立即重挂与恢复场景 `--force` 重挂）——未部署 keeper 的所有工作区常态即此态 |
   | 文件在位但不可读/解析失败 | 异常态 | 按**未管辖**履职但**禁 `--force` 顶替**（防误顶 keeper 哨兵）+先报总控确认管辖面，再按裁量履职 |

4. **keeper 回合单回合制三禁**：回合=keeper 按消息命中拉起的一次性 headless 执行（处理完本轮命中消息并回执后即结束，无待命窗无续挂义务，下一命中事件由 keeper 另行拉起新回合）。回合内三禁：**禁挂后台任务**（watch/长 sleep/开发服务器等一切常驻后台——回合内工作必须可退出）、**禁 sleep 保活**、**禁重挂**（无自挂哨兵可挂，值守归 keeper 进程，AI 零动作）。回合纪律句由 keeper 拉起时经 prompt 逐字注入：「无人值守回合内禁挂任何常驻后台任务（watch/长 sleep/开发服务器）——回合内工作必须可退出，处理毕即结束。」

配置建议（v0.5-b4 架构裁定修订）：**targets 全角色形态为正路**——总控/执行者/闲时窗坐标均可入管辖清单（2026-12-12 用户裁定翻转旧「默认不入」口径）。总控坐标入清单配 **role 分流模板**（见 §七收发室形态：登记+轻回执+重活留痕，禁决策禁派工禁 commit 禁 merge——呈批裁决仍走人开交互窗）；闲时窗坐标入管辖=支持组合（存活线照挂+watch 消息线归 keeper，见 idle-executor 技能分界句）。已接管坐标再开交互窗=只读观察（poll/status）或先从 keeper.json 清单移出——禁与回合同格双消费者（一格一人既有纪律）。

### 代挂哨兵退出码→keeper 动作（M-67 起）

keeper 子哨兵（watch 子进程）退出码与 keeper 侧行为对照表（判别代挂面排障先看此表；与上节 **keeper 服务自身**退出码表分立——彼表是 SCM 侧 keeper 进程的恢复策略，本表是 keeper 对子哨兵退出的分类处置，`internal/keeper/loop.go` classifyWatchExit 契约同源）：

| 子哨兵退出码 | 语义 | keeper 动作 |
|---|---|---|
| 0 | 命中新消息（stdout 命中 JSON） | 交 handler 拉起回合（重复命中走退避记账） |
| 4 | 被后继顶替（force 接管或 M-67 甲案死行换代），或注册被拒/值守中哨兵行已不存在 | 退让不反击，等下轮 tick 巡检（活行在=零 spawn） |
| 5 | 活哨兵在岗退让（M-53） | 零动作不重挂（防退让→秒退→再通知死循环） |
| 7 | serve 断线自愈窗耗尽自证退出（M-67） | 记 Warn 留痕（exit_code+stderr 片段），等下轮 tick 重挂（tick 间隔即天然退避；serve 恢复后 tick 自然补挂） |

### 子哨兵断线自愈行为（M-67 起，代挂/自挂通用）

watch 子进程对 serve 瞬态断线（重启窗/网络抖动/反代 5xx）不再当轮即死：自首次失败起进入重连循环，退避序列 1,2,4,5,5… 秒（封顶 5s），断线期每哨兵约 12 次/分钟探测。自愈窗内恢复=继续侦听（stderr 打断线/恢复两行横幅）；窗耗尽=先落 stderr 处置指引、再尽力注销、退 7（上表）。

- **自愈窗旋钮 `AITEAM_WATCH_HEAL_WINDOW`（主机级）**：取值=Go 时长字面（如 `90s`/`10m`/`1h`，裸数字非法——非法值 CLI 按用法错退 2 不静默降级），缺省 10 分钟。**主机级语义**：对本机全部 watch 进程生效（AI 窗/keeper 子哨兵/hook 补挂都经环境继承）——keeper 服务形态改此值须改服务环境（服务账户 env）或全局环境变量后重启服务；调大破「小于会话失联阈值 900s」的判据由运维自担。测试/演练用行内形态 `AITEAM_WATCH_HEAL_WINDOW=20s aiteam watch …`，勿写 profile（防泄漏到同机其它哨兵）。
- **重连窗内的哨兵行归属（M-67 甲案）**：断线超失活阈值（15s）后哨兵行 dead——此时任何补挂者注册（keeper tick 重挂/AI 恢复场景/另一实例）都是死行换代（旧删新插得新 id），不是「复活同 id」。原进程重连恢复后 poll 旧 id 必得 404，stderr 退位自诊断（现持有者+「已让位给后继哨兵」）退 4 结束——一格一哨自然恢复，无同 id 双进程并存。
- **巡检判据（status 签名）**：断线期（重连窗内）该坐标哨兵行呈 `alive:false`（或行已被换代顶替为新行）而 `evidence:"verified"`（同机 pid 真身核对仍过——进程活着在重连）的组合=「进程在岗、连接断开」的确定性判据；巡检自动化可据此区分「聋窗自愈中」与「哨兵真死」。
- **跨机部署升级序（A5）**：v0.6.2 起同机单二进制重启窗内混跑自消；**跨机部署（watch 主机与 serve 主机分置）升级序=先 serve 主机后 watch 主机**——反序窗与回滚窗内存在「新 CLI 重连循环 × 旧 serve upsert 复活同 id」的同 id 并存残余（首铃落点看轮询相位、窗耗尽 del 打掉共用行），serve 主机升级完成后自愈。

## 五、与原哨兵功能共存（渐进迁移）

**keeper 做好了，原本功能保留还是要什么处理？——共存，零代码改动，按坐标渐进迁移。**

- **零代码改动共存**：keeper 是新增的可选组件，不修改任何既有哨兵/收发链路。未部署 keeper 的项目行为与从前完全一致（keeper-managed.json 缺失=未管辖常态，照既有哨兵纪律自挂履职）。
- **管辖坐标 vs 未管辖坐标纪律分界**：同一套系统里两类坐标并存——keeper.json 清单内坐标由 keeper 代挂值守、按消息拉起回合（AI 零哨兵动作）；清单外坐标（含从未部署 keeper 的整个项目）完整保留 AI 自挂旧纪律。keeper 永不顶替既有哨兵（§四条 1），两类坐标互不干扰。重连窗内（行 dead）的原哨兵对 keeper 视同不在岗，非 force 补挂即死行换代，原进程重连后退 4 让位（M-67 甲案——见 §四「代挂哨兵退出码」表）。
- **按坐标渐进迁移**：想让某个坐标切入无人值守=把它加进 keeper.json 的 `targets` 清单（keeper 巡检落位 keeper-managed.json 声明文件后即接管）；想切回人工值守=从清单移出。一次一个坐标逐步迁，随时可回退。
- **keeper-managed.json 即启用入口**：对 AI 侧而言，「是否已被 keeper 接管」的唯一判定=工作区 `.aiteam/keeper-managed.json` 声明文件（§四条 3 判定四态表）——该文件由 keeper 巡检自动落位/回收，部署方不需要手工管理；卸载 keeper 或移出清单后记得人工核对清理该声明文件（§三 uninstall 的提醒清单）。

## 七、role 分流模板（收发室形态，v0.5-b4 起）

**总控坐标入管辖清单后，命中拉起的回合做什么？——role 分流：controller 坐标走「收发室」轻回合，非执行者姿态。**

- **机制**：keeper.json 坐标条目可选 `command_template_override` 字段（坐标级命令行模板覆盖）——非空=该坐标 spawn 用覆盖模板；缺席=回落 config 级 `command_template` 主模板（executor 坐标零感知零迁移）。两模板占位符契约同套校验（`{{MESSAGE}}`/`{{CWD}}`/`{{PROMPT_FILE}}` 三必需+`{{CLI_SESSION_ID}}` 可选+首 token 可定位性预检，配置期笔误即拒起）。
- **收发室边界全文**（controller 坐标覆盖模板携带的指令文案，B 拟 v1 候总控验收）：

  > 你是总控坐标的 keeper 代收回合（收发室形态）。本回合仅做三件事：①poll 消费本轮命中消息并 ack；②对需要确认的消息发 normal 级轻回执（确认已收，注明「收发室代收，候窗内人机处理」）；③重活留痕——需决策/派工/关批/合并的事项写入本工作区 docs/planning/iterations/ 对应账本或任务档，标注候总控窗内人机处理。**禁**：决策、派工、关批、git commit、merge、push。人在总控窗里另有人机通道，重活留痕勿动手。

- **示例（wrapper 形态，推荐）**——收发室文案由 wrapper 固化注入，占位符透传：

  ```json
  {"project": "aiteam", "column": "05", "session": "controller-A", "role": "controller", "cwd": "/path/to/repo",
   "command_template_override": "collector-relay.cmd {{MESSAGE}} {{CWD}} {{PROMPT_FILE}} {{CLI_SESSION_ID}}"}
  ```

  wrapper（collector-relay.cmd，部署者自备）内部组装收发室指令文案+调执行端。直连执行端形态亦可（生产主模板同形+收发室边界文案与消息正文合体注入 `-p`——具体参数面按执行端能力适配，三必需占位符必须在场）。
- **生产生效时序**：override 字段属 v0.5-b4 起的 keeper 能力——生产 keeper 服务仍跑 v0.5.0 安装件时**不认此字段**（加载即拒起），**生产注入收发室 override=v0.5.1 发布热换后**；过渡期总控坐标回合吃 config 主模板（executor 指引形态），总控格低流量+窗内人机通道为主，风险可控。

## 八、keeper_pid 降级兜底（两态自动切换的降级侧）

**keeper 进程死了，清单内坐标怎么办？——AI 侧判定表降级行接回消息线。**

- **判定口径**（§四条 3 表第二行）：声明文件中四参全等行在位，但该行 `keeper_pid` 验活失败（Windows 口径：`tasklist //FI "PID eq <pid>"` 查无该进程）→判未管辖→按既有哨兵纪律自挂接回消息线（代挂承诺已失效勿干等）。
- **两态自动切换**：窗（AI 会话）自挂哨兵在岗时 keeper 巡检零动作不顶替；窗哨兵丢失/keeper 代挂后窗恢复自挂，另一侧退让——值守面恒有一侧在岗，无需人工协调。
- **keeper 复活语义**：AI 降级自挂后 keeper 复活，见活哨兵零动作（不顶替），值守继续归 AI；仅当 AI 侧哨兵也消亡时 keeper 才重新代挂。
- **版本窗口注意（v0.5.0→v0.5.1）**：v0.5.0 写侧为单对象+「已在位不覆写」——keeper 实例更替（restart/崩溃恢复）后声明文件保持**旧实例 pid 与时间戳**（陈旧声明）。此时按降级行验活=误判未管辖（实况：2026-12-12 生产 restart 后声明 pid=旧实例已死，新实例活但声明未刷新）——AI 自挂兜底不与 keeper 冲突（复活 keeper 见活哨兵零动作），但值守面短时双轨。数组化+每 tick 全量重写（v0.5-b4）随 v0.5.1 热换后，声明 pid/managed_at 恒为新实例实时值，此窗口自然消除。

## 九、常见问题（keeper 面）

- **keeper 与 AI 自挂哨兵是什么关系？** keeper=无人值守执行端编排器（OS 常驻进程，命令族表 `keeper` 行）：对配置清单内坐标**代挂哨兵**并按消息命中拉起 headless AI 回合。管辖/未管辖分界=单一权威输入**工作区 `.aiteam/keeper-managed.json` 只读声明文件**（keeper 巡检对管辖坐标落位；AI 只认声明文件，不读 keeper.json 内部清单、不凭 status 观察判定）：文件在位且坐标四参全等=**已管辖**——零哨兵动作（禁挂/禁 `--force`/禁杀），回合由 keeper 按消息拉起；**文件缺失=未管辖（常态）**——未部署 keeper 的所有工作区常态即此态，照既有哨兵纪律自挂履职；文件在位但不可读/解析失败=**异常态**——禁 `--force` 顶替（防误顶 keeper 哨兵）+先报总控确认管辖面。过渡期**两形态并存认知**：keeper 未部署/未接管的坐标完整保留 AI 自挂旧纪律，keeper **永不顶替既有哨兵**（退让语义——已有 AI 自挂哨兵在岗时不接管不顶替）。观测语义口径：keeper 代挂坐标看板恒显在线（哨兵 ping 续期心跳）——**「在线」不再等价「AI 窗开」**；status 观察哨兵属主仅辅助参考（keeper 代挂哨兵与坐标同 session 名，人机不可辨）。
- **keeper 做好了，原本功能保留还是要什么处理？** 共存零改动渐进迁移——见[§五](#五与原哨兵功能共存渐进迁移)：keeper 不改任何既有链路，未管辖坐标照旧，按坐标入清单/移出清单随时切换与回退。
- **keeper 服务装好后回合一直拉不起来？** 按序核对：① `keeper-service.log`（keeper.json 同目录）有无启动校验诊断（配置字段问题看 §二字段表逐条对）；② 服务账户 PATH 里 node 可达（服务账户与交互账户 PATH 不同——§三部署前提④，先以演练配置单回合验证）；③ 服务是否 RUNNING 且非 STOPPED（对照 §三退出码映射表：SERVICE_EXIT_CODE=2 停态即配置校验失败拒起〔WIN32_EXIT_CODE=1066 服务专用码形态〕，看 log 定位字段；=1 停态即锁被占/开库失败类不自愈残留；强杀崩溃类由 RecoveryAction 递增拉起）；④ 频控闸（`max_runs_per_hour` 缺省 12 次/时）与并行闸（`max_concurrent` 缺省 2）是否已满。
- **服务快速重启后看到一条「查岗判死——已以 --force 接管重建值守」通报？** **预期行为**：服务停机=硬终止代挂哨兵、不发注销——哨兵行按残值窗 15s 失活成死行（既有设计）；15s 内快速重启后首 tick 查岗判死走 --force 接管+一条 important 通报（1h 窗去重）。非异常工单；运维册 §三停机面句同源。
- **卸载 keeper 后 AI 窗不挂哨兵了？** keeper-managed.json 声明文件残留——AI 按判定表读成「已管辖→零哨兵动作」而坐标失守。跑 `aiteam keeper uninstall-service --name <服务名> --config <keeper.json 绝对路径>` 获逐坐标残留提醒清单，人工核对删除对应工作区的 `.aiteam/keeper-managed.json` 后，AI 即恢复自挂旧纪律。

## 十、hook 观测层（zcode 宿主 hook，v0.5.2 Phase 1 起）

> 本节定位：不经 keeper、不增 serve 端点，用 zcode 宿主官方 hook 机制补「执行层事件」观测——Stop 回合边界写心跳（窗活跃可观测）+哨兵自愈补挂+PostToolUse 关键动作留痕。机制事实依据见 [research/2026-12-12-zcode插件与hook体系探证.md](planning/research/2026-12-12-zcode插件与hook体系探证.md)（7 事件全集/配置三源合并/headless 同链路）。

### 机制速览（配置前必读三条）

- **事件全集 7 种**：`SessionStart` / `UserPromptSubmit` / `PreToolUse` / `PermissionRequest` / `PostToolUse` / `PostToolUseFailure` / `Stop`——没有 Claude Code 的 `Notification`/`SessionEnd`/`SubagentStop`；**事件键写错整份配置失效**（宿主 `.strict()` schema，同文件内合法 hook 一并失效）。
- **配置三源合并**：用户级 `~/.zcode/cli/config.json` 的 `hooks.events`（**绕开信任门**）；项目级 `<workspace>/.zcode/config.json`（**带信任门**——首次生效需用户在宿主确认信任 workspace hooks）；插件级 `hooks/hooks.json`。headless（`--prompt`）与桌面同链路生效。
- **执行机制**：事件触发时宿主把 JSON（`sessionId`/`cwd`/`timestamp`/`toolName`/`toolInput`/`toolResponse` 等）写 stdin spawn hook 进程；**aiteam hook 失败后果两形态分述（M-51 勘误——原「hook 出错默认放行不阻塞回合」一句对退 2 场景不成立）**：①serve 不可达=降级退 0（不阻塞回合，stderr 留诊断——观测层恒 exit 0 除用法错）；②身份缺失/用法错=退 2——宿主对 hook 退出非零默认放行（可配 `onError: "deny"`，仅 PreToolUse 生效），但 **Stop 挂载位退 2 时宿主强制续跑烧 token**（`stopShouldContinue`+additionalContext 注入上限 `MAX_STOP_HOOK_CONTINUATIONS=3`；预审退 7 实锤=宿主源 configured-runner-callback.ts:128-130+hooks.ts:232-241；未来插件 hooks 并入方案前置=缺身份必须退 0，task-plugin.md 边界节已登记）。命令形态 `command`（shell 命令）与 `process`（args 数组直启）两种；matcher 按 `matcher` 字符串匹配。

### aiteam hook 命令（两入口，v0.5.2 起）

| 命令 | 挂载事件 | 行为 |
|---|---|---|
| `aiteam hook heartbeat --project <p> --column <c> --session <s> --role <r>` | Stop（每回合结束触发） | 写本地心跳文件 `~/.aiteam/heartbeat/<project>_<column>_<session>_<role>.json`（mtime 即活跃时刻）+查本坐标哨兵态，无活哨兵则自动补挂 watch（serve 不可达降级跳过，stderr 留诊断） |
| `aiteam hook action --project <p> --column <c> --session <s> --role <r> [--tool <name>] [--summary <text>]` | PostToolUse（matcher 过滤关键工具） | 追加事件文件 `<工作区根>/.aiteam/events.jsonl`（工作区根按 stdin JSON 的 `cwd` 字段定位，缺省回退 hook 进程 cwd） |

**心跳读侧一句话**：心跳文件 mtime 即活跃时刻，总控窗/看板（Phase 3）可直接读该文件判活跃，零 serve 端点。

**哨兵命中回执观测（服务端留痕，b8-W3 落地/M-54② 核验在案）**：watch 哨兵命中时服务端 poll 端点尽力回写该会话行 `sentinel_last_hit_at`（命中即注销哨兵行，故留痕落会话行不落哨兵行；留痕 UPDATE 失败 slog 降级零阻塞，命中语义不受影响；与 `--on-hit` 钩子完全独立——不开钩子也留痕）。观测面三处：①`aiteam status` 人类可读行「·命中 Ns 前」后缀；②`status --json` sessions[].`sentinel_last_hit_at`（`''`=从未命中）；③看板会话卡「哨兵·N 前命中」徽标。值守健康判读：在挂（sentinels 活）+近期命中=哨兵链路端到端活；在挂但久未命中=大概率只是没消息（空轮不记），配合信箱 unread 计数判读。

### 项目级 `.zcode/config.json` 配置样例（hook 命令内联身份四参，每坐标一行）

```json
{
  "hooks": {
    "events": {
      "Stop": [
        {
          "hooks": [
            {
              "type": "command",
              "shell": true,
              "command": "~/.aiteam/aiteam hook heartbeat --project <项目code> --column <栏目号> --session <会话名> --role <角色>",
              "timeoutMs": 10000,
              "statusMessage": "aiteam: 心跳上报…"
            }
          ]
        }
      ],
      "PostToolUse": [
        {
          "matcher": "Write|Edit|Bash",
          "hooks": [
            {
              "type": "command",
              "shell": true,
              "command": "~/.aiteam/aiteam hook action --project <项目code> --column <栏目号> --session <会话名> --role <角色>",
              "timeoutMs": 10000,
              "statusMessage": "aiteam: 动作留痕…"
            }
          ]
        }
      ]
    }
  }
}
```

- **每坐标一行**：同工作区多坐标观测=在 `hooks` 数组内逐坐标复制一行命令（身份四参各异）；`Stop` 条目无工具名故不配 `matcher`。
- **信任门提示**：项目级 hooks 首次生效需用户在宿主确认信任 workspace hooks（宿主信任面 `workspace-hook-trust*`，未确认时诊断 `config_project_hooks_pending_trust` 可见待信任态）；**用户级配置绕开信任门**。
- **事件键拼写红线**：`Stop`/`PostToolUse` 等事件键严格按上表 7 事件全集拼写——写错整份配置失效（`.strict()` schema 拒收，非静默忽略单条）。
- 样例条目字段形态（`type`/`shell`/`command`/`timeoutMs`/`statusMessage`）参照本机实跑 zusage 插件 hooks.json 活例；字段面以宿主 schema 为准（`adapters/src/config/schema.ts`，见探证报告 §一.4）。`~` 展开按部署机 shell 实情核（Windows 原生 shell 不展开 `~` 时改写绝对路径）。

### 用户级 `~/.zcode/cli/config.json` 配置样例（hooks.events 同款，绕开信任门）

在用户级 config.json 顶层对象内加 `hooks` 键，内容与上节项目级样例同款结构（`hooks.events` 下按事件名挂条目）——把上节 `hooks` 对象整体并入即可。用户级对本机**所有**工作区生效且免信任门确认，适合个人固定值守坐标；项目级只对单工作区生效，适合按项目精细配置。改前备份 config.json（事件键写错整份用户配置失效）。

### 排障（四症状速查）

| 症状 | 排查序 |
|---|---|
| hook 未触发 | ①配置层级与键拼写：用户级=`hooks.events`，项目级 `.zcode/config.json` 同构——层级错=整份不生效；②事件名是否在 7 全集内（写错整份配置失效，含同文件内其它合法 hook）；③项目级信任门是否已确认（宿主首次加载 workspace hooks 会弹信任确认，未确认=不生效，诊断 `config_project_hooks_pending_trust`）；④headless 与桌面同链路——一侧生效另一侧不生效先核两侧实际加载的工作区路径是否同一份配置 |
| 心跳文件未落 | ①home 解析：hook 进程的 `HOME`/`USERPROFILE` 与交互终端可能不同（服务账户/沙箱环境）——心跳落 hook 进程视角的 `~/.aiteam/heartbeat/`，先核该视角实际路径；②`~/.aiteam/heartbeat` 目录权限（不可写时 hook 失败默认放行不阻塞回合，stderr 留诊断） |
| 哨兵补挂未生效 | serve 不可达时**降级跳过属预期行为**（心跳文件照写，watch 补挂跳过，stderr 留诊断）——核 serve 可达性与 hook stderr；补挂遵守既有哨兵纪律：仅无活哨兵时补、不顶替在岗哨兵、`--force` 单发语义不破坏 |
| 事件文件未追加 | 事件文件落 `<工作区根>/.aiteam/events.jsonl`，工作区根按 **stdin JSON 的 `cwd` 字段**定位；stdin 无 `cwd` 字段时**回退 hook 进程 cwd**——找文件先核这两处（cwd 指向别处=事件落在别的工作区）；另核 matcher 是否匹配（工具名不在 `Write\|Edit\|Bash` 则根本不触发） |

与 keeper 的交接：v0.5.2 起 keeper 服务已卸载（退场态），本节 hook 观测层独立于 keeper 运行；候 keeper 重启时代，hook 心跳作为其门闸判活的活跃输入配合（配合设计候架构定案），当前零部署耦合。

## 十一、MCP server 运维（宿主挂载形态，v0.5.2 起）

> 本节定位：`aiteam mcp` 把四命令（send/poll/ack/status）挂成宿主原生 MCP 工具（stdio 子进程形态）。挂载配置样例（zcode/claude code/cursor 三家键形）见 README「aiteam MCP server」节，本节只记运维面。

### 部署要点

- **每坐标一实例**：一个 MCP 实例=一组身份四参（`--project <p> --column <c> --session <s> --role <r>` 启动必填，缺任一即退 2 不起环）——同工作区多坐标=挂多个 server 条目（条目名各异、身份四参各异）。身份四参即四工具调用的**默认身份**（工具参数显式传可覆盖）；一格一人纪律照旧，禁同格双实例双消费者。
- **serve 地址与令牌**：与 CLI 同款解析链（`--server`/`--token` 显式 flag 优先，缺省走 `.aiteam/cli.json` 五级查找）；MCP 实例零本地状态（会话注册/位点全在 serve 侧），serve 重启不要求重启实例。
- **stdio 是协议通道**：诊断只走 stderr（畸形入站行一行诊断，其余安静）——排查先看宿主日志里捕获的 stderr；stdout 零混写。
- **进程生命周期归宿主**：spawn/kill 随宿主会话走，stdin 关闭=自然退场（EOF 退 0），无守护无自动重连——宿主重开会话即新实例；`watch` 哨兵不做工具，值守面仍走 CLI（MCP 实例不承担值守）。

### 常见故障速查

| 症状 | 原因与处置 |
|---|---|
| 宿主里看不到 `aiteam_*` 四工具 | 宿主没拉起进程：核挂载配置键形（zcode=`mcp.servers`，claude code/cursor=`mcpServers`）与 `command` 路径（配置文件不展开 `~`/环境变量，用绝对路径）；zcode schema 严格——未知键整条丢弃（配置在而工具不在先核这条） |
| 挂载即失败/工具调用报用法错 | 身份四参缺失退 2：`aiteam mcp` 启动期缺任一身份参数即退 2（stderr 单行用法提示）——补齐 server 条目的 args 四参 |
| 工具调用 `isError:true` 文案「服务不可达 …（server=<addr>）」 | serve 不可达：服务未起或地址解析落空——核 serve 存活与 `--server`/cli.json；isError 是工具结果非协议错误（会话不断），文案与 CLI 同源，模型可读后自纠 |
| 工具调用 `isError:true` 409/404 类文案 | serve 业务拒绝原样透传（agent_conflict/column_not_found 等，CLI 同源文案）：按业务语义处置（如同格双活会话=收一窗再发） |
| 协议级 `-32602` | 参数面本地校验失败（缺必填/类型不符/未知工具），零网络发出——改对参数即可；`-32601`=未知方法（宿主调了 prompts 等未收录面，属预期：Phase 2 只做 tools，resources 面 Phase 3 起已收录） |


## 十二、zcode 插件运维（面板+工具两合一件，v0.5.2 Phase 3 起）

> 本节定位：本仓 `plugins/` 本地市场件（aiteam 插件=MCP 四工具+桌面看板面板+三件技能两合一）的装后运维面。安装动线与装后必配（身份四参+aiteam_bin 绝对路径，UI 步骤=用户侧动作）见 README「aiteam zcode 插件」节，本节只记更新/卸载/清理/排障。

### 更新与卸载回滚

- **更新动线**：改插件源码 → **同步升 manifest version 与市场条目 version 两处**（`plugins/aiteam/.zcode-plugin/plugin.json` + `plugins/marketplace.json`，不一致=装后版本幻影）→ 桌面插件市场页「刷新该市场」→ 插件详情「更新」→ 重启桌面实例生效。**源码不是热加载**：刷新只更新市场目录清单，更新/重装才换本地副本，重启才生效。
- **卸载=回滚**：`zcode plugins uninstall aiteam@<marketplace-id> --force`（非交互必带 `--force`）——卸载通道自动清 `installed_plugins.json`+cache 插件副本+`~/.zcode/cli/config.json` 的 plugins 配置（enabledPlugins/options）+`plugin-secrets.json`；hooks/mcp/面板随插件失效（Phase 1 手配 hooks 不受影响，独占生效）。**桌面安装位零写入**：插件全部产物落宿主 `~/.zcode/cli/plugins/` 面与市场注册文件（known_marketplaces.json），无 asar/引擎文件触碰——卸载即干净回滚，不需还原任何补丁。
- **残留清理面清单**（卸载自动清；异常中断/手工装后按此核对两处）：①`~/.zcode/cli/config.json` 的 `plugins.enabledPlugins` 与 `plugins.options["aiteam@<marketplace-id>"]` 键（user scope 普通键：身份四参/aiteam_bin/serve_url）；②`~/.zcode/cli/plugin-secrets.json`（serve_token 等敏感值与 workspace 级值落此）。

### 常见故障速查（五症状）

| 症状 | 原因与处置 |
|---|---|
| 工具面板全无（server 没拉起） | 装后必配缺漏：身份四参缺任一=server 启动退 2（stderr 单行用法提示，看宿主日志里捕获的 stderr）；`aiteam_bin` 路径错/不可达=spawn 直拉失败（不经 shell、`~` 不展开，用绝对路径，Windows 形如 `<aiteam 安装根>\aiteam.exe`）——「设置→插件→详情 Advanced」补配后重启会话 |
| 面板打不开（无侧栏入口/无面板资源） | 宿主不支持 `ui.surfaces` 面板面或 capabilities 缺（旧版宿主/非桌面形态）——宿主能力边界非缺陷；四工具面不受影响照用 |
| 面板开了但数据不自动刷新 | 宿主缺 resourceSubscribe 订阅能力（`experimental["zcode/resourceSubscribe"]`）——面板检测后降**纯拉态**（手动刷新兜底），非缺陷；另有会话关=推送源停（MCP server 随会话存亡），重开会话自愈 |
| 工具/面板报「serve 不可达」 | 板上态/信箱区降级提示（事件区本地直读不受影响）——核 serve 存活+`serve_url` 配置（置空走 `AITEAM_SERVER` 环境变量链，与 CLI/hooks 同源）与 `serve_token`（有令牌的 serve 必配）；插件自动更新轮询在不可达期指数退避（非卡死，恢复自愈） |
| 版本幻影（市场页与插件详情版本不一致/更新后无变化） | 市场条目 version 与 manifest version 不一致所致——本仓两处已取齐 0.1.0（dddf193 微调笔）；自维护市场改版时须同步升两处 version 再刷新市场页 |

## 十三、会话格预登记运维（M-55，v0.5.2 起）

### 机制速览（部署/升级前读三条）

1. **格=预登记资源**（迁移 v6 `role_registry` 表，存量库重开自动补表零手工）：总控=户籍警——`aiteam role register` 预登记合法格后，执行者方可声明（身份四头心跳链）与收信（direct 投递）。声明端/投递端双校验共用判定源（registry∪sessions 双轨）。
2. **窗=预注册白名单制（v0.5.3 M-58 一格一人，会话行级贯穿）**：`--session <窗名>` 绑定窗后，声明端窗名判存（registry.session∪sessions.name 同坐标双轨）未命中→404 `session_not_registered`+register --session 教学句——**非登记声明零建行**（role 放行→新 session 名 upsert 零拦截的污染面根治：跨项目误建行/对家 18 栏 -/_ 双窗名行同根因）。一格一人闸：同 role 已绑窗名时第二窗名登记→409 `session_window_taken`+现有窗名提示（换名=先撤旧窗名登记再绑新名）；role 格预登记（不带 --session）不受闸。空值 session 行（role 格）不参与窗名白名单，仅参与格判存。
3. **存量迁移=方案 c 双轨（升级零打断）**：存量 sessions **不自动转**预登记；校验按「该 role/窗名在该栏**从未出现过**」判新——sessions 历史行（含存量错名格、已失联死行）幂等放行（格白名单+窗白名单双轨），registry∪sessions 皆无才 4xx。效果=错名新格/新窗不再产生（根治增量）+**升级时全部现役窗零打断**。板上遗留错名格治理属候办，不阻塞升级。
4. **豁免面（M-58 空栏缝制收敛）**：`controller` 声明豁免**仅空栏**（registry∪sessions 双空的栏=总控上桌首建 bootstrap 缝，缝后自然闭合）——非空栏 controller 照判存（格+窗名双闸，「全部不能创建」对 controller 同生效）；role register/list 端点完全豁免心跳链（登记自举——CLI 身份四参复用表达目标格，`--role` 即登记目标）。幂等补绑：role 格先登记（无窗）后 `--session` 补绑放行（空→非空信息增量），换绑（非空→非空）不放行。

### 登记运维动线（总控视角）

```bash
# 预登记执行者格+绑定窗（一格一人：同 role 至多一窗名；幂等重放回显 already registered；
# role 格先登记后 --session 补绑同语义）
aiteam role register --project proj-a --column 05 --session executor_D --role executor_D

# 观测该栏登记清单（registry 面；sessions 存量格经 status/session list 对照）
aiteam role list --project proj-a --column 05
```

**空栏 bootstrap 动线（总控上桌）**：全新栏 registry∪sessions 双空时总控 controller 声明走空栏缝放行（首建无需预登记）；缝后（任一登记/会话行落库）controller 与执行者同受双闸——总控自身窗名也须 `role register --role controller --session <总控窗名>` 预注册。

### 错名拒绝面与逃生门

- 声明被拒（`role_not_registered`）：错误文案附该栏已存在格清单+登记命令教学句——执行者正确动线=回执总控登记，**勿自行换名**。
- 投递被拒（`target_not_found`）：附 -/_ 形态近邻候选指认（`executor-A` → 提示形近 `executor_A`，对家实战连环坑形态）；全新格（无变体命中）附全清单教学。
- 逃生门 `--allow-new`（send）：显式强投跳过校验直投（语义=「我确认要新建此格」）——预派场景**正路=先 role register**，allow-new 是兜底不猜不回退。

### 常见故障速查

| 症状 | 判定与处置 |
|---|---|
| 升级后现役窗突然被拒 | 双轨判定应放行存量格——若被拒核该 role 在 sessions 有无历史行（`session list`）；无历史行=它本就是新格，走 role register 正路 |
| role register 被拒 invalid_role | 形态闸三形态外（与心跳中间件同一规约：controller/executor/executor_<标识>）——改合法形态再登记 |
| 声明被拒 session_not_registered | 窗名未预注册（一格一人白名单制）——总控 `role register --session <窗名> --role <角色>` 补绑；换名动线=先撤旧窗名登记再绑新名（非空→非空换绑不放行） |
| role register 被拒 session_window_taken | 同 role 已绑他窗名（一格一人）——文案带现有窗名；确要换名=撤旧绑新，第二窗名直接登记不放行 |
| registry 登记了但仍被拒 | 核登记域与声明/投递域是否同 (project,column)——格域精确不外溢（05 登记的格在 06 仍拒） |
| MCP aiteam_send 同样被拒 | 正常=双端校验 CLI/MCP 两形态同源生效（走同一 serve handler，零差异）；确认非缺陷 |

## 十四、身份绑定运维（M-60，v0.5.3 起）

### 机制一段

**主轴=服务端绑定表+全通道自动加载**：调用面自动携带窗凭据（宿主会话 id）→serve 绑定表（`session_bindings`，迁移 v7）解析→身份自动加载——AI 零记忆零传参，身份四参从「调用参数」降格为「一次性声明+服务端登记」。触发源三通道：CLI env `ZCODE_SESSION_ID`（宿主 Bash 注入）、MCP call_tool `_meta.session_id`（宿主每请求下发）、hook stdin session_id（Phase B 接入）；keeper headless/裸终端无窗凭据=显式传恒可用（向后兼容硬闸，现状零破坏）。

### 绑定链与解析序

- **声明即绑定**：首次调用显式传身份四参+请求携带窗凭据→serve 绑定落表→此后该窗全通道自动。窗关重开=新窗 id→重声明一次即重绑（贴窗文本本就含四参，零新增动作）。
- **解析链恒序**：显式四参 > 窗凭据绑定（命中回填/未命中 `404 binding_not_found`+教学句，不回落默认值）> 硬错（MCP `-32602`/CLI 退 2 教学句）。
- **最近绑定 wins+回显机械闸**：同窗 id 重绑=行覆盖（自愈闭环）；每次成功调用结果尾行/响应头 `identity=<项目>/<栏目>/<会话>/<角色> (bound|declared)` 回显所用身份——回显不对即显式传纠正一次=重绑。

### 写入权双闸

- ①id 形态：`sess_<uuid>` 41 位主会话形态；含 `${` 字面量拒（直配形态漏展开防护）；`sess_subagent` 前缀拒落表（子代理仅请求级解析→404 教学句→显式传，子代理纪律本就显式传零新增负担）。②`runtime_scope=main`。
- 双闸=拒写不拒解析：形态不合的凭据头照发请求级解析（恒未命中），只拒绝落表。

### 表运维

- 直查：`sqlite3 <库文件> "SELECT * FROM session_bindings"`（host_session_id 主键一行一窗；bound_at/last_used_at 观测活跃度）。
- **清理策略（30 天定案，task-cleanup-s6s7 T1 落地）**：serve 启动时顺手 prune `last_used_at` 早于 30 天的死窗残留行（零自动运行中开销；重开窗=新 id 重声明即重绑自愈，旧行无复活路径——清理零语义损失；阈值常量可调 store/session_bindings.go bindingPruneAgeDays）。
- 存量库升级：迁移 v7 自动补表（v0.5.2 现役库重开即得，零手工）；禁手工建表（迁移链单一权威）。

### 退役清单（自动加载已取代面）

- **单份默认身份挂载参数**（`aiteam mcp --project …` 四参/插件 manifest mcpServers 身份参数）：自动加载正路取代之——manifest 四参清除与 userConfig 四项退役随 Phase B 同批（过渡期 manifest 仍挂=面板工具照常，`aiteam mcp` 裸形态已合法）。
- **env 旧 AITEAM_* 导出**（progress git hook 用，init.go 既有）：与新通道并存互不影响（运维册 §十既有说明照旧）。

### 信任边界（诚实记录）

env/`_meta` 可伪造=与现状声明面（身份四头）**同级不升不降**——绑定机制不新增信任假设；serve 收紧（M-50 候裁）时代统一覆盖。

### 常见故障速查（身份绑定面增补）

| 症状 | 判定与处置 |
|---|---|
| CLI 退 2「缺少身份四参…且 env ZCODE_SESSION_ID 未设置」 | 无窗凭据环境（keeper/裸终端/SSH 直跑）——显式传四参，或首次显式传成功一次即服务端绑定（下窗重开自动） |
| CLI/MCP 收 `404 binding_not_found` | 该窗 id 未绑定（新窗首次裸跑）——显式传一次即绑；或核绑定表 `SELECT * FROM session_bindings` 是否含本窗 id |
| 回显 `identity=…` 不是预期身份 | 同窗 id 被重绑（接替顶岗=新身份声明覆盖，设计内）——本窗显式传一次即重绑纠正 |
| env 是 `${ZCODE_SESSION_ID}` 字面量 | 直配形态漏展开防护被拦（退 2 教学句）——检查宿主 env 注入配置，勿在配置文件里写占位符字面量 |
| 子代理调用被拒 | `sess_subagent` 前缀拒落表（仅请求级解析）——子代理纪律本就显式传四参，显式传可用 |

### 身份绑定节增补（Phase B：hook 通道与插件 hooks）

- **hook 通道（v0.5.3 Phase B）**：`aiteam hook heartbeat/action` 显式身份四参优先（现状零破坏）；显式缺→stdin `session_id` 凭据头-only→serve 绑定解析回显契约双头取身份（与 CLI env/MCP `_meta` 同一 hop1 形态）。未命中/解析失败=stderr 诊断+降级 exit 0（观测层恒 0 惯例）；stdin 无 id=用法错退 2（现状口径）。**覆盖面=主窗 only**（T0 实证：子代理不触发 PostToolUse hook——子代理身份走显式传，纪律本就如此）。
- **插件 hooks（M-59 ③随 Phase B 落地）**：装插件即带 `hooks/hooks.json`（Stop 心跳+PostToolUse 动作观测，wrapper 单文件跨平台调 `aiteam hook`）+wrapper 二进制探测链 AITEAM_BIN→~/.aiteam/aiteam(.exe)→PATH；无 aiteam 静默 exit 0 恒不阻塞宿主。**身份=绑定解析自动（用户零手编）**。生效语义=宿主启动时快照 hooks 配置——**装插件/改 hook 配置后须重启会话生效**（T0 实证配置不热加载）。
- **单份默认身份退役（v0.5.3 Phase B 落地）**：插件 manifest mcpServers 身份四参已清除（裸 `aiteam mcp` 正路——绑定解析自动加载）；userConfig 四项（project/column/session/role）已删。**已装旧版插件升级动线=更新插件后删四项配置**（残留无害但冗余）；`aiteam_bin`/`serve_url`/`serve_token` 三键保留。
- **M-58 P2-2 空栏缝并发双建运维条（纯文档，先例口径）**：全新空栏两个总控会话同时声明 controller 可能双建格（registry UNIQUE 冲突一个 409 一个成功——低概率高影响面）。清理动线（手工，库只读红线例外需用户授权）：`sqlite3 <库> "SELECT * FROM role_registry WHERE project_id=? AND column_id=? AND role='controller'"` 核对错建行→`DELETE FROM role_registry WHERE id=<错建行 id>`（不动 sessions/位点）；风险=操作期间声明面短暂无闸，建议停窗操作。先例=2026-12-13 本机已实操一次。

## 哨兵证据分级与 keeper 查真身重建（v0.6 M-63/M-65，W-A 批）

**status 字段段（`status --json` additive）**：`sessions[].sentinels[]` 元素增 `pid`/`hostname`/`last_ping_at`/`age_sec`/`evidence` 五键（`alive`/`id`/`role` 保留零变化，旧客户端忽略未知键）；信箱行 `mailboxes[]` 增 `sentinel_detail` 合并视图（同信箱多哨兵行最强证据优先 verified>degraded>residual，同强度取哨兵 id 最小；`sentinel` 三态字符串键零变化）。watchdog 等字面计数消费者不受涉（`"alive":false` 键原样）。

**evidence 查岗证据三态**（serve 侧 best-effort 查岗，装配面单源）：

| evidence | 判定 | 语义 |
|---|---|---|
| `verified` | 同机（hostname EqualFold）+pid 进程存活+进程创建时刻 ≤ started_at 三重全过 | 查岗为活——真身可信 |
| `degraded` | 同机但 pid 已死 / pid 复用（创建时刻晚于 started_at） | ping 残值误导形态——keeper 将在残值窗内 `--force` 重建（**接管残值窗最长约 45s**：哨兵失活阈值 15s+tick 30s 量级） |
| `residual` | 跨机 / pid 缺失（存量行）/ 核验异常 | 仅 ping 证据——行为等价现状（跨机兼容显式声明） |

**keeper 查真身行为面**：keeper tick 消费 serve evidence——`degraded` 残值行→spawn 带 `--force` 接管（同 tick 至多一发三重闸）+判死重建 important 通报落 controller 格（身份=被重建坐标四参复用既有会话行）；serve 连续 3 tick 不可达→日志升级 ERROR，恢复后补发一次性 important 通报（keeper 级单通报代表身份）。通报键=坐标+1h 时间窗计数（窗内首报去重、窗满再报升级第 N 次）。keeper 启动日志明示「接管残值窗最长约 45s」。

**看板资产节**：会话行哨兵 pill 在 `evidence=degraded` 时显式文案「哨兵·查岗存疑」（title 教学句含 --force 重建与残值窗句）；verified/residual 文案零变化。
