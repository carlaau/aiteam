# keeper 部署运维（无人值守执行端专册）

> 本册定位：keeper 无人值守执行端的部署与运维专册——keeper.json 配置字段全集、Windows NSSM 服务部署、编排纪律、与原哨兵功能的共存迁移、keeper 面常见问题。
> 导航：[返回 README](../README.md) ｜ 相邻册：[安装配置（人类一步步配置手册）](安装配置.md) ｜ [接入指南（多机多客户端接入详解）](接入指南.md)

## 一、keeper 是什么

keeper = **无人值守执行端编排器**（OS 常驻进程，命令族表 `keeper` 行）：对 keeper.json 清单内坐标**代挂哨兵**，并按消息命中**拉起 headless AI 回合**（回合内 AI 以 `.agents/skills/online-executor/SKILL.md` 为契约履职），外加巡检自愈。它解决的问题是：已接入的坐标不再需要人开着 AI 窗口挂哨兵值守——消息来了 keeper 自动拉起一个回合处理并回执，全程无人值守。

- 启动形态：`aiteam keeper --config <keeper.json 绝对路径>`（`--config` 显式路径**必填**，无隐式缺省落点——服务账户 profile 下隐式路径会静默指错位，keeper 对缺配置文件直接拒起）；实况参数以 `aiteam keeper --help` 为准。
- 长期部署：经 OS 服务托管常驻（Windows 用本册 §三 NSSM 三脚本；服务名惯例 `aiteam-keeper`，与 serve 的 `aiteam` 服务同前缀可区分）。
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

## 三、服务部署（Windows NSSM）

`aiteam keeper` 随终端存活——长期部署注册为 OS 常驻服务。官方仓提供三脚本代跑装/卸/重启（内容以各脚本头注释为准，此处给用法速览）：

| 脚本 | 动作 | 用法（管理员 PowerShell） |
|---|---|---|
| `scripts/keeper-service-install.ps1` | 安装（install + 托管参数 set + 启动） | `powershell -File scripts/keeper-service-install.ps1 -BinPath "<安装根>\aiteam.exe" -ConfigPath "<keeper.json 绝对路径>" [-ServiceName aiteam-keeper] [-NssmPath nssm]` |
| `scripts/keeper-service-uninstall.ps1` | 卸载（stop + remove confirm；不碰 keeper.json/库文件/工作区） | `powershell -File scripts/keeper-service-uninstall.ps1 [-ServiceName aiteam-keeper] [-ConfigPath <keeper.json 绝对路径>] [-NssmPath nssm]` |
| `scripts/keeper-service-restart.ps1` | 重启（stop 容忍未运行 + start） | `powershell -File scripts/keeper-service-restart.ps1 [-ServiceName aiteam-keeper] [-NssmPath nssm]` |

参数口径（三脚本通用）：

- `-ServiceName` 缺省 `aiteam-keeper`（生产名惯例）；**演练/E2E 一律传演练专用名**（如 `aiteam-keeper-demo`），不与生产名冲突。
- `-BinPath` / `-ConfigPath` 必填且须存在，脚本内部再强制绝对化校验（服务账户 profile 下 `~` 解析不可靠）。
- 三动作（装/卸/重启）**均需管理员令牌（UAC 提权）**——NSSM 写注册表与服务控制需管理员权限，这是**部署方在环项**：无法无人值守自动部署，须部署者亲自提权执行。

安装脚本的托管参数要点（NSSM 能力面）：AppDirectory=keeper.json 所在目录（服务缺省工作目录兜底）；AppStdout/AppStderr 同指 keeper.json 所在目录 `keeper-service.log`（keeper 自身日志走 stderr，不重定向则散失）；AppRotateOnline=1 在役日志轮转（字节阈值 `nssm set <服务名> AppRotateBytes <字节>` 阈值运维自定）；**AppExit 2=Exit**——退出码 2 是 keeper 配置校验失败拒起，选 Exit 让服务停在可见 STOPPED 态并留事件日志（避免缺省 Restart 以约 4 分钟一次无限重启持续写 ERROR）。

幂等语义：install 对已存在服务报错退出 1（先 uninstall 或改演练专用名）；uninstall 对不存在的服务提示无需清理退出 0；restart 对未注册服务报错退出 1（先 install）。

### 部署前提五项（install 脚本头注，逐项核对）

1. **范围**：三脚本仅覆盖 Windows NSSM 形态；systemd/launchd 等 OS 形态候后续迭代——服务参数同理（`keeper --config <绝对路径>`），可手工照搬 [安装配置 §8](安装配置.md#8-服务自启开机常驻可选) 的 serve 先例。
2. **服务运行账户**：NSSM 缺省 LocalSystem——keeper.json 与工作区路径读权限按实际部署账户核对；**部署风险**：keeper 拉起的无人值守回合为 yolo 档 AI，缺省 LocalSystem 等于让自动执行的 AI 以 SYSTEM 权限落机器，生产建议换专用最小权限账户（`nssm set <服务名> ObjectName <域>\<账户> <密码>`）。
3. **路径全绝对化**：`--config` 必须显式绝对路径（keeper 自身拒起隐式路径，同口径）。
4. **执行端依赖**：headless 回合依赖 node 在 PATH + provider 配置文件路径（`provider_config_path` 显式绝对路径，含密钥不入仓）；**服务账户的 PATH 与交互账户不同**——部署后先以演练配置单回合验证执行端可达再上生产。
5. **部署安全口径（分形态）**：**单机部署**=serve 监听强制回环（`aiteam-config.json` 的 `listen` 改 `127.0.0.1:8310`）+token 开启；**多机团队形态**=回环不可用，**token 强制开启+网络隔离指引**（防火墙把 8310 端口限制在可信网段）——keeper 的回合由消息命中拉起，serve 不开 token 且全网监听时，任何可达的发送方都能触发 keeper 拉起 AI 回合（无人值守 yolo 回合面），务必按形态收紧。

### 服务级自愈演练指引（部署方在环项）

真实装/卸/重启三动作需 UAC 提权，属**部署方在环项**——上生产前按序演练一遍：

1. **演练隔离三绑定**：演练配置的 server/db_path/坐标一律指向 temp 演练环境（勿绑生产库）；坐标用演练专用身份（如 `demo-p` / `demo-01` / `executor_demo`，禁用生产真实身份）；工作区=带独立 `.aiteam/cli.json` 指 temp 的临时目录。
2. **装**：以演练专用服务名跑 install 脚本，确认服务 RUNNING、keeper-service.log 无校验诊断。
3. **单回合验证**：向演练坐标发一条消息，确认 keeper 拉起回合、回执落库、回合退出（执行端可达性验证——服务账户 PATH 与交互账户不同，此步必做）。
4. **自愈**：`nssm restart` 或强杀 keeper 进程后重启，确认启动回收三步序（清扫遗留进程树→running 回合迁 queued→进巡检）与断电自愈形态正常。
5. **卸**：跑 uninstall 脚本（给 `-ConfigPath` 可获逐坐标 keeper-managed.json 声明文件残留提醒清单——**只打印提醒不自动删**：卸载/移出清单后声明文件残留会让 AI 窗按判定表误读「已管辖→零哨兵动作」而坐标失守，删除须人工核对执行）。

## 四、编排纪律四条

keeper 作为无人值守编排器，行为面冻结四条纪律（权威出处：`internal/keeper/loop.go` 挂载策略与 v0.5 b1/b2 冻结 spec）：

1. **不顶替 + 退让**：keeper 对清单内坐标只在**无活哨兵**时才 spawn 代挂哨兵——已有 AI 自挂哨兵在岗时不接管不顶替（「不顶替」）；与既有哨兵/回合冲突时 keeper 退让（代挂禁 `--force`，被顶替方 poll 404 退位语义不受破坏）。keeper **永不顶替既有哨兵**。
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

## 五、与原哨兵功能共存（渐进迁移）

**keeper 做好了，原本功能保留还是要什么处理？——共存，零代码改动，按坐标渐进迁移。**

- **零代码改动共存**：keeper 是新增的可选组件，不修改任何既有哨兵/收发链路。未部署 keeper 的项目行为与从前完全一致（keeper-managed.json 缺失=未管辖常态，照既有哨兵纪律自挂履职）。
- **管辖坐标 vs 未管辖坐标纪律分界**：同一套系统里两类坐标并存——keeper.json 清单内坐标由 keeper 代挂值守、按消息拉起回合（AI 零哨兵动作）；清单外坐标（含从未部署 keeper 的整个项目）完整保留 AI 自挂旧纪律。keeper 永不顶替既有哨兵（§四条 1），两类坐标互不干扰。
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
- **keeper 服务装好后回合一直拉不起来？** 按序核对：① `keeper-service.log` 有无启动校验诊断（配置字段问题看 §二字段表逐条对）；② 服务账户 PATH 里 node 可达（服务账户与交互账户 PATH 不同——§三部署前提④，先以演练配置单回合验证）；③ 服务是否 RUNNING 且非 STOPPED（AppExit 2=Exit：停态即配置校验失败拒起，看事件日志与 log 定位字段）；④ 频控闸（`max_runs_per_hour` 缺省 12 次/时）与并行闸（`max_concurrent` 缺省 2）是否已满。
- **卸载 keeper 后 AI 窗不挂哨兵了？** keeper-managed.json 声明文件残留——AI 按判定表读成「已管辖→零哨兵动作」而坐标失守。跑 uninstall 脚本带 `-ConfigPath` 获逐坐标残留提醒清单，人工核对删除对应工作区的 `.aiteam/keeper-managed.json` 后，AI 即恢复自挂旧纪律。
