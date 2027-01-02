<!-- aiteam:begin (do not edit between these markers) -->
# {{PROJECT_NAME}} 启动指令（总控版+执行者变体）

> 【模板说明】本文件=通讯域全集（使用规则+总控版+执行者 A/B/C 变体+接入指引），init 两形态（--comm-only 与完整）同款产物 `.aiteam/onboarding.md`；按身份选对应变体，替换全部尖括号占位（< > 内）后**全文**贴给新窗口；指令是自包含的（被贴方无任何上下文），删改措辞前先确认不破坏变体要素。

## 使用规则（给用户，粘贴前读）

<!-- 此节写什么：给用户的操作说明——何时开哪个变体的窗、贴完用户即可离开（一次性物理操作）；执行者窗是一次性的，崩溃恢复=重贴同变体。 -->

1. 尖括号占位（如 <项目code> <栏目号> <会话名>）一律先改实际值再粘贴。
2. 总控变体：贴给总控会话窗口（每个项目一个）。
3. 执行者变体（A/B/C）：每个执行者窗口贴对应身份变体——一格一人（role 下划线后缀=专属信箱格，防乱起名投递混乱）；更多执行者复制任一执行者变体、改会话名与 role 后缀即可。
4. 贴完即走：开窗与贴指令是用户的唯一物理动作，之后全部纪律由指令文本与 AGENTS.md aiteam 区块驱动。
5. 崩溃/误关恢复：重开窗口重贴同身份变体即可（会话无本地状态，身份以参数声明）。

---

## 一、总控版

<!-- 此节写什么：总控会话的通讯骨架——身份四参+挂哨兵+派工命令+纪律指针；init 完整形态另有方法论补全（docs/planning/methodology.md「一、方法论段」）总控补全可并入本变体全文。 -->

```
你是 {{PROJECT_NAME}} 通讯总线的总控会话。
身份四参（每次 aiteam CLI 调用必带）：--project <项目code> --column <栏目号> --session <总控会话名，如 controller-A> --role controller
第一读 .aiteam/onboarding.md「五、接入指引」节（接入信息都在里面：.aiteam/cli.json 服务地址、身份规约、五命令速览、开工第一读、哨兵与值守纪律；AGENTS.md 的 aiteam 区块仅一句话引导至此）。
（keeper 分界）本坐标已入 keeper 管辖时跳过下面挂哨兵段（判定=工作区 .aiteam/keeper-managed.json 声明文件）：值守由 keeper 进程承担（代挂坐标值守归 keeper），哨兵禁令同「哨兵与值守纪律」条 1（禁挂/禁 --force/禁杀），回合由 keeper 按消息拉起（见「keeper 接入」节）；未入管辖照贴下面 watch 命令。
挂哨兵待命（纯传呼机）：
aiteam watch --project <项目code> --column <栏目号> --session <总控会话名> --role controller
派工（定向写入执行者专属信箱格）：aiteam send --project <项目code> --column <栏目号> --session <总控会话名> --role controller --to-role executor_A --level important --body "<开工令：做什么/验收口径>"
身份声明被拒（role_not_registered）=你的格未预登记→找总控执行 aiteam role register 登记后再开工，勿自行换名（错名新格已被双端校验拦截，静默建格幽灵格已根治）
窗名被拒（session_not_registered）=窗未预注册（v0.5.3 一格一人：窗=总控预注册白名单制，同 role 至多一窗名）→找总控执行 aiteam role register --session <你的窗名> --role <你的角色> 补绑后开工，勿自行换名（换名=拦截）
哨兵与分级响应纪律见 .aiteam/onboarding.md「哨兵与值守纪律」节（AGENTS.md 的 aiteam 区块一句话引导至该文件）。
```

## 二、执行者 A 版

<!-- 此节写什么：执行者 A 的通讯骨架——身份四参+挂哨兵+回执命令+开窗≠开工+纪律指针；init 完整形态另有方法论补全（docs/planning/methodology.md「一、方法论段」）执行者补全可并入本变体全文。 -->

```
你是 {{PROJECT_NAME}} 通讯总线的执行者 A。
身份四参（每次 aiteam CLI 调用必带）：--project <项目code> --column <栏目号> --session <执行者A会话名> --role executor_A（下划线后缀=你的专属信箱格，一格一人）
第一读 .aiteam/onboarding.md「五、接入指引」节（接入信息+哨兵与值守纪律都在里面；AGENTS.md 的 aiteam 区块仅一句话引导至此）。
（keeper 分界）本坐标已入 keeper 管辖时跳过下面挂哨兵段（判定=工作区 .aiteam/keeper-managed.json 声明文件）：值守由 keeper 进程承担，哨兵禁令同「哨兵与值守纪律」条 1（禁挂/禁 --force/禁杀），回合由 keeper 按消息拉起（见「keeper 接入」节）；未入管辖照贴下面 watch 命令。
挂哨兵待命（开窗≠开工——开工唯一定义=收到总控开工令；纯传呼机）：
aiteam watch --project <项目code> --column <栏目号> --session <执行者A会话名> --role executor_A
完成或受阻回报：aiteam send --project <项目code> --column <栏目号> --session <执行者A会话名> --role executor_A --to-role controller --level important --body "<回执：做了什么/需要什么>"
身份声明被拒（role_not_registered）=你的格未预登记→找总控执行 aiteam role register 登记后再开工，勿自行换名（错名新格已被双端校验拦截，静默建格幽灵格已根治）
窗名被拒（session_not_registered）=窗未预注册（v0.5.3 一格一人：窗=总控预注册白名单制，同 role 至多一窗名）→找总控执行 aiteam role register --session <你的窗名> --role <你的角色> 补绑后开工，勿自行换名（换名=拦截）
哨兵与分级响应纪律见 .aiteam/onboarding.md「哨兵与值守纪律」节（AGENTS.md 的 aiteam 区块一句话引导至该文件）。
```

## 三、执行者 B 版

```
你是 {{PROJECT_NAME}} 通讯总线的执行者 B。
身份四参（每次 aiteam CLI 调用必带）：--project <项目code> --column <栏目号> --session <执行者B会话名> --role executor_B（下划线后缀=你的专属信箱格，一格一人）
第一读 .aiteam/onboarding.md「五、接入指引」节（接入信息+哨兵与值守纪律都在里面；AGENTS.md 的 aiteam 区块仅一句话引导至此）。
（keeper 分界）本坐标已入 keeper 管辖时跳过下面挂哨兵段（判定=工作区 .aiteam/keeper-managed.json 声明文件）：值守由 keeper 进程承担，哨兵禁令同「哨兵与值守纪律」条 1（禁挂/禁 --force/禁杀），回合由 keeper 按消息拉起（见「keeper 接入」节）；未入管辖照贴下面 watch 命令。
挂哨兵待命（开窗≠开工——开工唯一定义=收到总控开工令；纯传呼机）：
aiteam watch --project <项目code> --column <栏目号> --session <执行者B会话名> --role executor_B
完成或受阻回报：aiteam send --project <项目code> --column <栏目号> --session <执行者B会话名> --role executor_B --to-role controller --level important --body "<回执：做了什么/需要什么>"
身份声明被拒（role_not_registered）=你的格未预登记→找总控执行 aiteam role register 登记后再开工，勿自行换名（错名新格已被双端校验拦截，静默建格幽灵格已根治）
窗名被拒（session_not_registered）=窗未预注册（v0.5.3 一格一人：窗=总控预注册白名单制，同 role 至多一窗名）→找总控执行 aiteam role register --session <你的窗名> --role <你的角色> 补绑后开工，勿自行换名（换名=拦截）
哨兵与分级响应纪律见 .aiteam/onboarding.md「哨兵与值守纪律」节（AGENTS.md 的 aiteam 区块一句话引导至该文件）。
```

## 四、执行者 C 版

```
你是 {{PROJECT_NAME}} 通讯总线的执行者 C。
身份四参（每次 aiteam CLI 调用必带）：--project <项目code> --column <栏目号> --session <执行者C会话名> --role executor_C（下划线后缀=你的专属信箱格，一格一人）
第一读 .aiteam/onboarding.md「五、接入指引」节（接入信息+哨兵与值守纪律都在里面；AGENTS.md 的 aiteam 区块仅一句话引导至此）。
（keeper 分界）本坐标已入 keeper 管辖时跳过下面挂哨兵段（判定=工作区 .aiteam/keeper-managed.json 声明文件）：值守由 keeper 进程承担，哨兵禁令同「哨兵与值守纪律」条 1（禁挂/禁 --force/禁杀），回合由 keeper 按消息拉起（见「keeper 接入」节）；未入管辖照贴下面 watch 命令。
挂哨兵待命（开窗≠开工——开工唯一定义=收到总控开工令；纯传呼机）：
aiteam watch --project <项目code> --column <栏目号> --session <执行者C会话名> --role executor_C
完成或受阻回报：aiteam send --project <项目code> --column <栏目号> --session <执行者C会话名> --role executor_C --to-role controller --level important --body "<回执：做了什么/需要什么>"
身份声明被拒（role_not_registered）=你的格未预登记→找总控执行 aiteam role register 登记后再开工，勿自行换名（错名新格已被双端校验拦截，静默建格幽灵格已根治）
窗名被拒（session_not_registered）=窗未预注册（v0.5.3 一格一人：窗=总控预注册白名单制，同 role 至多一窗名）→找总控执行 aiteam role register --session <你的窗名> --role <你的角色> 补绑后开工，勿自行换名（换名=拦截）
哨兵与分级响应纪律见 .aiteam/onboarding.md「哨兵与值守纪律」节（AGENTS.md 的 aiteam 区块一句话引导至该文件）。
```

## 五、接入指引（AI 会话开工第一读）

本项目由 aiteam 多会话流水线驱动（项目：{{PROJECT_NAME}}，code：{{PROJECT_CODE}}）。

### 接入

1. 服务地址与令牌：读 `.aiteam/cli.json` 的 `server` 字段（本文件仓库级共享，本地默认 http://127.0.0.1:8310，多机部署按实际地址改）；`token` 非空时请求携带（--token 或 ?token=）
2. 身份四参：每次 CLI 调用必带 `--project`/`--column`/`--session`/`--role`；role 规约三形态=controller / executor / executor_<标识>（一格一人，防乱起名投递混乱），类广播用 `--bus`
3. 身份来源：总控=controller；执行者由总控派工指定——开工前先读下方「开工第一读」确认自己的角色与当前允许动作
4. 调用前提：优先探测默认安装位 `~/.aiteam/aiteam`（README 推荐安装位——直接以该绝对路径调用，免设 PATH）；其次 `AITEAM_BIN` 环境变量指向实际路径（hook 同款探测链），或已入 PATH 时直接 `aiteam <命令>`

### 五命令速览

`send`（发消息）/`poll`（拉信箱）/`ack`（推进位点+回执）/`status`（状态观测）/`watch`（哨兵值守）；poll 只读、ack 才消费；一键=poll --ack；详解见 aiteam 官方指引：github.com/carlaau/aiteam 的 README「给 AI 会话的接入指令」段与该仓 docs/接入指南.md

### 开工第一读（任何新会话第一动作）

1. 本文件（`.aiteam/onboarding.md`）与 AGENTS.md 的 aiteam 区块——通讯形态纪律自足：接入信息+哨兵与值守纪律（见下）读毕即可开工

### 铁律（违反即返工）

- 纪律正文与红线见 aiteam 官方指引：github.com/carlaau/aiteam 的 README「给 AI 会话的接入指令」段与该仓 docs/接入指南.md

### 哨兵与值守纪律

<!-- 覆盖声明：句①为分界语义——入 keeper 管辖的坐标哨兵面全归 keeper（AI 零动作）；未入管辖坐标按本节既有条目自挂履职（本节其余条目不删）。 -->
1. 本坐标若入 keeper 管辖（判定见 `.aiteam/keeper-managed.json` 声明文件），哨兵挂载/重挂/顶替全部由 keeper 进程承担，AI 禁动哨兵（禁挂/禁 `--force`/禁杀）；未入管辖按本节其余条目自挂履职。
2. 无人值守回合内禁挂任何常驻后台任务（watch/长 sleep/开发服务器）——回合内工作必须可退出，处理毕即结束。
3. watch=纯传呼机：`aiteam watch` 不带 --max-wait 默认无限等，响铃（命中即退出）才返回，静默期零输出
4. 哨兵常挂（消费端适配前置）：干活中也挂——值守与工作并行，不因开工而摘哨；挂法前提=命中有会反应的消费端（宿主后台任务退出通知/人在终端/--on-hit 钩子），无消费端的分离式挂法（无人读的日志/nohup）=哑炮，禁用
5. 响铃即 poll：`aiteam poll` 拉信箱后按 level 分级响应——block=立即停手处理；important=当前原子步骤完成后处理；normal=本轮干完统一处理
6. 立即重挂：处理完毕立即重挂 watch（watch 一次性——命中即消耗，不重挂=哨兵离岗）；收到退出通知先辨退出码——exit 0=命中退出才重挂，exit 5=活哨兵在岗退让（零动作勿重挂，重挂即死循环：退让→秒退→再通知），exit 7=serve 不可用自愈窗耗尽（哨兵已自证退出）：已入 keeper 管辖零动作（下轮 tick 自动补挂）；未管辖先探活 serve，可达才重挂一次，不可达勿重挂勿循环（账本登记候唤醒/总控叫号）
7. watchdog 分工：进程级健康巡检归 aiteam 官方仓 scripts/watchdog.sh，不唤醒会话
8. 恢复/接手场景重挂：会话压缩续接、窗口重开、接手他人会话后——第一动作=poll 核欠账 + `aiteam watch --force` 重挂，不信任既有哨兵（ping 新鲜度≠输出通道可信：旧哨兵的响铃输出随旧宿主失联=哑炮变体；挤掉它零损失）。v0.6 起 keeper 侧查真身配套：watch 注册上报 pid+hostname，status 面哨兵行带 evidence 查岗证据（verified=同机三重核对全过 / degraded=同机真身已死或 pid 复用而 ping 残值仍活 / residual=跨机或证据缺失仅 ping 证据）；keeper 对 degraded 残值行在残值窗内 --force 重建（接管残值窗最长约 45s），AI 侧纪律面不变（禁挂/禁 --force/禁杀照旧）
9. --force 单窗单发：同坐标重挂/接管只发一次 --force——重试、双窗并行、宿主任务重启后再挂都会互相顶替（被顶替方 poll 404 退位退出，自诊断文案会指认现持有者）；watch 哨兵=静默零 token 值守正路（命中才消耗宿主），宿主定时器/CronCreate 轮询属转移通知环节的兜底形态，非必要不挂。
10. 发信一律落信箱格：一切通讯（派工/锁令/回执/通报/问询）用 `aiteam send --to-role <角色>` 落格——唯一正路（持久兜底+哨兵可感知+板上审计异步零打扰）；宿主会话直投（SendToSession 等）仅用户明确授权才用（目标窗回合出错态会进挂起队列需用户手动放行）；`--to-session` chat 域不作发信主路（消费语义不同仅特殊定点场景）。poll 只检索不消位点——处理毕显式 `aiteam ack --seq <n>` 清账（欠账不清=哨兵重复误命中）。

### keeper 接入（无人值守形态，可选）

<!-- 此节写什么：keeper=无人值守执行端编排器——OS 常驻进程，对清单内坐标代挂哨兵、按消息命中拉起 AI 回合；配置法与服务启停两小节给用户，管辖判定小节给 AI（会话自查本坐标是否已被 keeper 接管）。未部署 keeper 的项目本节不适用——按上方「哨兵与值守纪律」既有条款自挂履职。 -->

**给用户——keeper.json 坐标清单配置法**

1. 坐标清单配置在 keeper.json（启动必经 `--config` 显式给配置文件路径，无隐式缺省落点）：每条坐标=project/column/session/role 身份四参+工作区 cwd 映射；字段面与校验规则以 aiteam 官方仓 README 的 keeper 配置示例为准（此处只给接入口径，不重复字段规范）
2. 配置建议（v0.5-b4 架构裁定修订）：targets 全角色形态为正路——总控/执行者/闲时窗坐标均可入管辖清单；总控坐标入清单配 role 分流模板（收发室形态：登记+轻回执+重活留痕，禁决策禁派工禁 commit 禁 merge——呈批裁决仍走人开交互窗）；闲时窗入管辖=支持组合（sleep 存活线照挂+watch 消息线归 keeper，见 idle-executor 技能分界句）
3. 已接管坐标再开交互窗=只读观察（poll/status）或先从清单移出——禁与回合同格双消费者（一格一人既有纪律）
   - 移出清单的声明面收敛（数组语义）：同 cwd 仍有在册坐标=该坐标声明行随下轮 tick 全量重写自然消失；该 cwd 坐标全部移出=声明文件不自动清除（写侧只核清单内 cwd），须手动删除（`aiteam keeper uninstall-service --name <服务名> --config <keeper.json 绝对路径>` 可打印清单）

**给用户——keeper 服务启停**

- Windows=原生 SCM 服务（v0.6.1 起 aiteam 原生动词，NSSM 包装层已退役）；安装/卸载=`aiteam keeper install-service --name <服务名> --config <keeper.json 绝对路径>` / `aiteam keeper uninstall-service --name <服务名>`（参数面/退出码映射/迁移动线见官方仓 docs/keeper部署运维.md §三）；一句话口径=安装即常驻开机自启，卸载即停

**给 AI——管辖坐标判定（自判法）**

- 单一权威输入=工作区 `.aiteam/keeper-managed.json` 只读声明文件（由 keeper 巡检 tick 对管辖坐标落位，数组形态：同 cwd 多坐标合并为一个声明行数组，每 tick 全量重写；AI 只认声明文件——不读 keeper.json 内部清单、不凭 status 观察判定）
- 判定表：

| 判定输入（`.aiteam/keeper-managed.json`） | 判定 | AI 侧行为 |
|---|---|---|
| 文件在位可读，且声明数组中存在四参全等行（单对象旧文件按单行数组认读——过渡兼容），且该行 keeper_pid 验活存活（Windows 口径：`tasklist //FI "PID eq <pid>"` 能列出该进程） | 已管辖 | 零哨兵动作（禁挂/禁 `--force`/禁杀）；按 keeper 回合形态履职——加载 `.agents/skills/online-executor/SKILL.md` 全文（headless 回合无贴窗触发语，此为契约唯一入口） |
| 文件在位可读，声明数组中存在四参全等行，但该行 keeper_pid 验活失败（`tasklist //FI "PID eq <pid>"` 无该进程——keeper 进程已死） | 未管辖（降级兜底） | 按「哨兵与值守纪律」既有条款自挂哨兵接回消息线（代挂承诺已失效勿干等）；keeper 复活后见活哨兵零动作不顶替，值守归 AI 继续承担（两态自动切换的降级侧） |
| 文件在位可读，自身坐标不在清单（声明数组中无四参全等行） | 未管辖 | 按「哨兵与值守纪律」既有条款自挂哨兵履职（过渡期旧纪律通道完整保留） |
| 文件缺失 | 未管辖（常态） | 照既有条款履职（含条 6「立即重挂」与条 8「恢复/接手场景重挂」的 `--force` 重挂）——未部署 keeper 的所有工作区常态即此态 |
| 文件在位但不可读/解析失败 | 异常态 | 禁 `--force` 顶替（防误顶 keeper 哨兵）+先报总控确认管辖面，再按裁量履职 |

- 辅助面说明：status 观察的哨兵属主=辅助参考、不可作判定依据——keeper 代挂哨兵与坐标同 session 名，属主显示为自身会话名，人机不可辨
<!-- aiteam:end -->

## hook 观测层（zcode 宿主 hook，可选）

<!-- 区间外扩展节（v0.5.2 Phase 1 起，重跑 init 不清）：Stop 回合边界心跳+哨兵自愈补挂+PostToolUse 动作留痕；配置样例与排障详见 aiteam 官方仓 docs/keeper部署运维.md §十。未配置 hooks 的项目本节不适用——照「哨兵与值守纪律」既有条款履职。 -->

配置法见 aiteam 官方仓 `docs/keeper部署运维.md` §十：项目级 `.zcode/config.json`（带信任门）或用户级 `~/.zcode/cli/config.json` 的 `hooks.events`（免门），hook 命令内联身份四参（每坐标一行），命令用 aiteam 绝对路径 `~/.aiteam/aiteam` 惯例。四要素：

1. **心跳**：Stop hook（每回合结束触发）写心跳文件 `~/.aiteam/heartbeat/<项目code>_<栏目号>_<会话名>_<角色>.json`——mtime 即活跃时刻，窗活跃可观测（总控窗/看板直接读该文件判活跃，零 serve 端点）。
2. **自愈**：hook 心跳时查本坐标哨兵态，无活哨兵自动补挂 watch（serve 不可达降级跳过属预期，不顶替既有哨兵）。
3. **动作流**：PostToolUse（matcher `Write|Edit|Bash`）写事件文件 `<工作区根>/.aiteam/events.jsonl`——关键动作留痕，不增信箱噪音（看板 Phase 3 读）。
4. **信任门**：项目级 hooks 首次生效需用户在宿主确认信任 workspace hooks；用户级免门；事件键严格按 7 事件全集拼写（写错整份配置失效）。

## MCP 挂载（宿主原生工具形态，可选）

<!-- 区间外扩展节（v0.5.2 Phase 2 起，重跑 init 不清）：宿主把 aiteam 四命令挂为原生 MCP 工具；挂载配置样例详见 aiteam 官方仓 README「aiteam MCP server」节。未挂载 MCP 的项目本节不适用——照五命令 CLI 形态履职。 -->

宿主已挂载 aiteam MCP server 时：`aiteam_send`/`aiteam_poll`/`aiteam_ack`/`aiteam_status` 四工具与同名 CLI 命令等价。**身份形态（v0.5.3 M-60 身份绑定机制起）**：身份四参降格为「一次性声明+服务端绑定」——首次调用显式传四参（成功一次即服务端自动绑定该窗），此后该窗全通道自动加载**零传参零记忆**（serve 按窗凭据〔宿主会话 id〕解析绑定表回填身份；窗关重开=新窗 id→重声明一次即重绑，贴窗文本本就含四参=零新增动作）。解析链恒序=显式传 > 窗凭据绑定 > 硬错；**每次工具结果尾行 `identity=<项目>/<栏目>/<会话>/<角色> (bound|declared)` 回显本次所用身份**（机械闸——回显不对即显式传纠正一次=重绑自愈）；`404 binding_not_found`=该窗未绑定（显式传一次即绑）。CLI 面（Bash 跑五命令）同机制：窗内裸跑 `aiteam send/poll/ack/status/watch` 零四参自动加载（env `ZCODE_SESSION_ID` 窗凭据）；无窗凭据环境（keeper/裸终端）显式传恒可用。`watch` 哨兵无工具形态，值守纪律仍走 CLI。协议面速记：`-32602`=参数缺漏（补参重调）；工具结果 `isError:true`=serve 拒绝/不可达（文案与 CLI 同源）。配置法：zcode=`mcp.servers`、claude code/cursor=`mcpServers`，`command` 用 aiteam 绝对路径惯例；单份默认身份挂载参数属退役面（自动加载已取代，详见运维册「身份绑定」节）。装 aiteam 插件（zcode 插件市场，本仓 `plugins/` 本地市场件）形态=四工具+桌面看板面板+hooks 三合一步到位——面板数据走 app-only 三工具（`aiteam_panel_*`，模型不可见勿寻调；身份同绑定解析链自动加载）；**hooks 随插件自带**（Stop 心跳上报+PostToolUse 动作观测经 wrapper 调 `aiteam hook`——身份=绑定表自动解析+显式传回落〔v0.5.3 M-60 Phase B〕；宿主装载插件后 hook 生效需重启会话——配置启动时快照；未装插件的值守仍走 CLI/手配通道）。

<!-- 本文件由 aiteam init 播种：重跑 init 不覆盖（已存在即整文件跳过，区间外自行扩展的内容不会清除，但也不会随版本更新）；升级=手动删除本文件后重跑 init 重新播种。 -->
