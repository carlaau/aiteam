# aiteam

开源的「借助 AI 快速实现企业级项目开发」组合体：**跨机分布式多会话通讯中枢（软件）+ S0~S7 多会话流水线开发方法论（文档包）**，MIT 协议发布。

**跨机器、跨客户端、人远程盯全局**：一台服务机、多台开发机、任意 AI 客户端（zcode / Claude Code 等一切可调 bash 的会话工具）——散布在各台电脑上的 AI 会话经 CLI 接入同一个消息中枢（不丢不重+哨兵唤醒），按文档包方法论组成一支并行开发团队；人从浏览器看板远程监督全局、按会话对话、随时插话。单机起步、随时扩多机（客户端只改服务地址，零迁移成本）。

```
 开发机 A (zcode)          开发机 B (Claude Code)          任何浏览器
 ─ executor_A ──┐          ─ executor_B ──┐                 ┌─ 看板(全局+对话) ─
                ▼                          ▼                 ▼
          ╔═════════════════════════════════════════════════════╗
          ║   服务机：aiteam serve（单二进制 · SQLite · :8310）   ║
          ║   消息必达（库存储+哨兵唤醒） · 资源登记 · 进度/审计   ║
          ╚═════════════════════════════════════════════════════╝
```

## English TL;DR

**aiteam** = a cross-machine communication hub for AI agent teams (single Go binary + SQLite: send/poll/ack/status/watch + a web board) **plus** an S0–S7 multi-session development methodology that `aiteam init` seeds into your own project.

- **Use the product**: start `aiteam serve` on a server machine, connect your AI sessions via the CLI (see the quick start below), then optionally run `aiteam init` in *your own project* to bootstrap the methodology.
- **Hack the source / contribute**: fork this repo, build with `bash scripts/build.sh`, pass the pre-commit gates (`bash scripts/check.sh` + `bash scripts/check-sanitize.sh --strict`). MIT licensed.
- **Two scenarios, one bus**: development collaboration (with or without the S0–S7 methodology pack — `aiteam init` seeds it, `--comm-only` skips it), and non-code AI collaboration (images, docs, reviews, cross-checks): any agent-capable client (local command or MCP, e.g. ZCode, Doubao, WorkBuddy) joins the bus directly, so humans stop being the copy-paste relay between AI tools.

## 核心能力一览

- **跨机分布式协作**：单点服务 + N 机接入，会话不挑客户端——分散在各机的 AI 会话像坐在同一间办公室（信箱/位点/回执）；人经只读看板全局监督、按会话对话
- **信号收发不丢不重**：定向 / 总线 / 会话对话三形态消息，全局唯一序号、服务端权威时间戳、阻断级消息强制回执闭环（未消费窗口内发送方可撤回 direct/chat——bus/block/receipt 除外）
- **一条命令恢复现场**：会话上下文压缩 / 重开后，`status` 单命令输出各栏目在途状态、待消费、阻断未回执、哨兵活性、时间窗
- **资源冲突机械闸**：端口 / 测试账号段 / 测试数据段先登记后使用，与在用资源冲突的登记直接拒绝
- **人机各得其所**：AI 会话走 CLI，人看 Web 看板（只读全局状态 + 按会话对话）
- **部署极简**：Go 单二进制 + SQLite 单文件（WAL 模式），拷贝到内网任一空目录启动即就绪

![aiteam Web 看板——桌面三列布局（暗色主题）：项目-栏目-会话树 ｜ 对话面板 ｜ 总线消息流](docs/assets/board-desktop-dark.png)

## 适用场景：不止于开发

**aiteam = 通讯中枢 + 可选方法论文档包**：`aiteam init` 播种 S0~S7 流水线骨架（planning 模板 + 技能包）；`aiteam init --comm-only` 只装纯信箱总线——两档通讯能力完全一致，方法论不强加。

**场景一 · 开发协同**：AI 会话以「项目 / 栏目 / 会话 / 角色」四参挂上总线，五命令构成拉取式信箱——任务派发、DONE 回执、block 级插队、跨项目路由。想要完整迭代纪律的团队配合 init 播种的方法论文档包走 S0~S7；已有自己研发流程的团队 `--comm-only` 纯信箱即够。

**场景二 · 非开发的 AI 协同**（`--comm-only` 自然入口）：做图、做文档、做走查等非代码工作同样适用——协调信息与上下文走总线，产出物走共享存储路径引用。

**例：做一份产品宣传手册**——你对资料 AI 下要求，它整理出要点提纲发上总线；文案 AI 接力产出初稿；配图 AI 按文案出图，把共享盘里的图片路径发回来；校对 AI 对照你的原始要求逐项核对、把问题清单发回。你在看板上看到每一步往来，随时插话改方向——不在任何两个工具之间复制粘贴。

更多形态：

- **设计走查**（设计师）：AI 出三版海报，另一个 AI 对照需求清单逐项挑毛病（文案/字体/风格），修完再走一轮直至清零；
- **文档评审**（行政/法务）：起草 AI 出标书或制度稿，评审 AI 以挑错角色逐段核对数据与条款一致性，分歧处人来裁；
- **数据复核**（财务/运营）：一个 AI 出月度报表，另一个 AI 独立复算关键数字，对不上直接回消息指到差异行。

判断标准：**多方、多轮、上下文重、周期性**的协同收益最大；两方一轮的小事用 IM 更快。

| 维度 | IM 群 + 人肉搬运 | aiteam 总线直连 |
|---|---|---|
| 上下文保真 | 人转述丢一层，对面 AI 多问一轮 | 结构化全文机器对机器，逐字不丢 |
| 到达时延 | 取决于人何时看屏幕 | poll / watch 秒级 |
| 可审计 | 消息滚走、文件过期 | 全局序号 + 不丢不重 + 看板时间线 |
| 分级打断 | @ 消息与刷屏 | block / important / normal 三级 |

**两条边界，如实说明**：①参与者 AI 须为 agent 形态——支持本地命令或 MCP 连接的客户端均可（ZCode、豆包、WorkBuddy 等）；纯网页对话工具接不进来。②总线传文本不传文件——产出物请落共享存储，消息里引用路径。

## 第一次用：把仓库地址交给 AI 引导安装

最常见的起步方式 = 把本仓库（GitHub）地址发给一个 AI 会话说「帮我装这个」。AI 会话按下面两问判定形态，再沿对应动线引导（各步细节见[安装配置](docs/安装配置.md)册，本节只做分流）：

**第一问：内网已经有人把 aiteam 服务（serve）起起来了吗？**

- **已有人起好，我只是接入** → 形态 C「仅装 CLI」：跳过一切服务端步骤——只做 [§2 获取二进制](docs/安装配置.md#2-获取二进制) 的 PATH 安装 + [§5 单机与多机接入](docs/安装配置.md#5-单机与多机接入) 把服务地址指向服务机（向服务提供者要两样：服务机地址、token 是否开启）→ 然后直接按 [给 AI 会话的接入指令](#给-ai-会话的接入指令) 收发。
- **没有 / 我是第一个** → 第二问。

**第二问：aiteam 服务和你的 AI 会话在同一台电脑上吗？**

- **同一台（最简起步，推荐先用这个跑通）** → 形态 A「单机」：[§2 安装](docs/安装配置.md#2-获取二进制) → [§3 起服务](docs/安装配置.md#3-配置与启动服务服务机上) → [§4 首个项目动线](docs/安装配置.md#4-首个项目全动线)（`<服务机>` 填 `127.0.0.1`；内网同事仍可浏览器访问 `http://<本机内网IP>:8310/` 看板）。
- **不同台 / 要多人多机协作** → 形态 B「多机」：服务机走 [§2 + §3](docs/安装配置.md#3-配置与启动服务服务机上)，各客户端机走 [§2 + §5](docs/安装配置.md#5-单机与多机接入)（服务机防火墙放行 8310）。从形态 A 平滑升级到 B 只需各客户端改服务地址，零迁移成本。

三种形态的汇合点相同：[给 AI 会话的接入指令](#给-ai-会话的接入指令)（五核心命令收发）+ 可选 [`aiteam init`](#在你的项目里启用这套开发方法论) 启用完整开发方法论；装好后的日常参考 [详细使用说明](#详细使用说明)。

本文其余部分按读者分段：**[给 AI 会话的接入指令](#给-ai-会话的接入指令)**（整块复制进会话窗口即可行动）→ **[人类一步步配置](#人类一步步配置)**（从零到首个项目跑通，完整手册见[安装配置](docs/安装配置.md)册）→ **[详细使用说明](#详细使用说明)**（命令族 / 退出码 / FAQ）。

## 给 AI 会话的接入指令

> 启动指令只含两要素：**你是谁**（`--session` + `--role`）+ **听哪**（`--project --column` 信箱）；「干什么」不写进指令，由总控经信箱信号下发。下面整块复制进 AI 会话窗口即可，零文档依赖。

```bash
# ===== aiteam 接入指令（自包含；把 <服务机>/<会话名>/<角色> 按分配替换）=====
# 示例中 <xxx> 均为占位符：替换为实际值，勿保留尖括号
# （Windows cmd 下 < 是重定向符，保留尖括号会直接报错）
# 工作目录：项目 git 仓库根（send 的镜像审计行落 ./.aiteam/）
# 单机部署（服务端与客户端同一台电脑）：<服务机> 一律填 127.0.0.1——零配置，默认即本机
# aiteam 命令不在 PATH 时先试默认安装位：~/.aiteam/aiteam（推荐安装位，绝对路径直接调用，免设 PATH）
# 约定：下文 … 代表你的身份四参（每次 CLI 调用必带，缺漏=本地校验退出 2）：
#   --project proj-a --column 05 --session <会话名> --role <角色>

# 1) 检测服务是否已在跑
curl -m 3 http://<服务机>:8310/api/v1/ping

# 2) 无服务则在服务机上后台起一个（config/db 自动落 exe 所在目录，与执行命令时
#    所在目录无关；PATH 已装直接 aiteam serve，想让服务目录自持二进制则先拷贝进去用 ./aiteam serve）
aiteam serve &

# 3) 登记项目与栏目（两层：先项目后栏目）
#    3a. 空库首建（服务端还没有任何项目）才需要：CLI 必带身份四头，而身份要挂在
#        已存在项目/栏目下，首建时不存在即 404 死锁；服务端只对下面两条登记端点
#        豁免身份四头（token 开启时仍需 -H "Authorization: Bearer <token>"），
#        故用 curl 自举。服务端已有项目（ping 后 project list 能查到）则跳过 3a。
#        ⚠️ 自举 curl 不带 name（Windows 下 curl 命令行发中文 body 会编码损坏入库乱码；
#        name 省略合法）——中文名建好后在下一步 update 里用 CLI 补（CLI 路径编码正常）：
curl -X POST http://<服务机>:8310/api/v1/projects -H "Content-Type: application/json" -d '{"code":"proj-a"}'
curl -X POST http://<服务机>:8310/api/v1/projects/proj-a/columns -H "Content-Type: application/json" -d '{"code":"05"}'
#    自举后勿重放 register（409 project_exists）；补挂会话身份+补中文名用幂等 update：
aiteam project update --code proj-a --name "示例项目" …
aiteam column update --project proj-a --code 05 --name "S4 写码" …
#    3b. 非空库（服务端已有项目/栏目）：直接 CLI 登记——「登记什么」与「挂在哪里」
#    分开：目标统一走 --code，身份四参挂你所属的**已存在**域（--project/--column 均
#    须已登记）。--column=身份挂靠位：登记新栏目时勿把新栏目号填进 --column（会被
#    404「身份挂靠栏目 <code> 不存在」挡下，文案附正解指引）：
aiteam project register --project <已存在项目> --column <已存在栏目> --session <会话名> --role controller --code proj-a --name "示例项目"
aiteam column register --project proj-a --column <proj-a 内已存在栏目> --session <会话名> --role controller --code 05 --name "S4 写码"
#    （新项目尚无任何栏目可挂靠时，其**首栏目**仍走 3a 的 curl 建档再 update 补名——
#    column register 的身份 --column 须挂父项目内已存在栏目，无栏目即无 CLI 路径）

# 4) 身份四参规约（信箱按 role 分格、一格一人；规约外值服务端拒收 invalid_role）
#    controller        总控，单值
#    executor          执行者；换班=后到者用裸值顶岗（同一格换人）
#    executor_<标识>   多执行者各占一格（如 executor_A / executor_web-1）
#    类广播（面向全体）不用 role 目标，发消息改用 --bus

# 5) 收发与值守（…=你的身份四参）
aiteam poll …        # 拉自己信箱；幂等重拉不推进位点，重复执行安全——poll 只读、
                     # ack 才消费；一键=poll --ack
                     # 防呆（role 错格自判）：本格无定向消息而同栏目他格有未消费定向时，
                     # stderr 出一行「提示：本格（role=<你的role>）无定向消息；同栏目
                     # role=<格> 格有 N 条未消费定向——若你的身份应为该格，检查 --role
                     # 是否填错」（多格逐格一行，超 5 格聚合为一行；stdout 零改动，
                     # --json 模式提示照出）
aiteam send … --to-role controller --level important --body "05 栏目完成，请验收"
                     # 定向回复总控；级别 normal|important|block（默认 normal）
                     # 跨项目定向：加 --to-project <项目code>（仅与 --to-role/--to-session
                     # 组合，--bus 不支持跨项目）——发到同服务另一项目的目标角色/会话
aiteam ack …         # 处理完推进消费位点；block 级消息须逐条 --receipt <seq> 回执——
                     # poll 只读、ack 才消费；一键=poll --ack
aiteam watch … &     # 后台哨兵值守信箱，命中新消息即退出（退出码 0）唤醒你；注册上报 pid+hostname，status 面哨兵行带 evidence 查岗证据（v0.6：keeper 对同机真身已死的残值行自动 --force 重建）
# 命中行带投递面标注：HIT seq=<n> level=<l> kind=<k> target=<t>——
# kind=direct→target=目标角色值（定向信投的格）；chat/receipt→
# target=会话对话流；bus→target=栏目广播仅总控。哨兵响而 poll 本格
# 无定向消息且出上面防呆提示=信在别的格，核对你的 --role 是否填错
# keeper 分界：本坐标已入 keeper 管辖（判定=工作区 .aiteam/keeper-managed.json
#   声明文件在位且坐标四参全等）时跳过上面 watch 行——值守由 keeper 代挂、
#   回合由 keeper 按消息拉起，AI 禁动哨兵（判定法见 .aiteam/onboarding.md
#   「keeper 接入」节）；未入管辖照上面 watch 行自挂

aiteam history … --level block --json   # 查历史消息（block 级含回执状态）

# 6) 恢复现场（上下文压缩 / 重开后的第一条命令，响应 <5 秒）
aiteam status --project proj-a --column 05 …   # 单栏目现场
aiteam status --global …                       # 或跨项目全局总览

# 脚本判据：退出码 0 继续主流程；rc>=3（服务不可达/服务端拒绝）呈报或重试；
# rc==5 手工补镜像行（勿重发 send）。
```

详细机制（配置字段 / token / 会话编制 / 故障语义）与多机部署见[接入指南](docs/接入指南.md)；S0~S7 流水线方法论见[流水线总纲](docs/planning/_template/pipeline-overview.md)。

## 人类一步步配置

从零安装到首个项目跑通的完整人类手册见 **[docs/安装配置.md](docs/安装配置.md)**：安装二进制 → 服务机配置启动 serve → 登记项目与栏目 →（可选）`aiteam init` 启用方法论 → AI 开窗自动接入（或贴[文首接入指令](#给-ai-会话的接入指令)）→ 开干——含 Web 看板详解、日常运维四件事、卸载反向清除清单、服务自启（Linux systemd / Windows 原生 SCM 服务——v0.6 起 `aiteam serve install-service` 单命令自装、NSSM 包装层退役 / macOS launchd）与操作面常见问题。keeper 无人值守执行端的部署与配置见 **[docs/keeper部署运维.md](docs/keeper部署运维.md)**。

## 在你的项目里启用这套开发方法论

aiteam 不只是通讯中枢——配套完整的 **S0~S7 多会话流水线开发方法论**（本仓库 v0.1.0 即由该流程完整产出——开发过程实录未随开源发布）。在你的项目里启用，一条命令起步：

```bash
cd <你的项目根>
aiteam init --project <项目code> --name "<项目名>"
# 生成物（幂等，重跑只补缺不覆盖）：
#   .aiteam/           onboarding.md（启动指令·通讯域全集：贴窗变体本体）+ cli.json（服务连接配置）
#   AGENTS.md/CLAUDE.md aiteam 接入区块（开工第一读=.aiteam/onboarding.md；区块外你的内容零触碰）
#   docs/planning/     渲染件 11（占位符已按你的项目参数渲染）——项目级 6：project-status.md（红绿灯，
#                      当前允许/禁止动作）/executor-contract.md（执行者契约）/methodology.md（方法论段）/
#                      CONTEXT.md（术语表）/maintenance.md（维护清单）/s0-s7-stages.md（S0~S7 阶段模板）+
#                      首迭代骨架 5：iterations/v0.1/ 四件（charter.md 立项档/PRD.md/tech-design.md 技术设计/
#                      development-task.md 任务档）+specs/INDEX.md（spec 登记簿）
#   docs/planning/_template/  模板全套 21 件原样播种（占位符不渲染，供复制取用——见下「完整一套」）
#   docs/dev-guide/    base.md 工程通用纪律（§5.5 拓扑节按 --topology 注入）
#   .agents/skills/   17 个方法论执行技能（契约五步链引用的 Skill 实体；merge：
#                      同名保留你的现有版本，仅新增缺失）
#   .git/hooks/        post-commit 进度自动上报（--vcs svn 时跳过，改 progress 手动上报）
# 完整一套：_template/ 模板体系=演进件源——方法论文档包 21 件随本仓库发布（上列渲染件与 onboarding
#           的模板源+流水线总纲/S0~S7 阶段模板/spec·plan/adr/charter 等模板），init 播种后模板随项目可得：
#           新迭代立项、功能级设计文档直接取模板复制，第三方可整体循用
# 新迭代立项：从 _template/ 复制四件（charter/PRD/tech-design/development-task）进 iterations/vN/
#             + specs/ 登记入 INDEX（动线详解见接入指南 §⑬）
# 模板升级：模板骨架稳定默认不升级；如需新版模板=手动删除 _template/ 后重跑 init
# 可选：--topology distributed   多机协作拓扑（WIP push + fetch 前置的纪律节变体）
#       --no-skills               跳过技能包（默认装，见上）
```

迭代目录命名从 `iterations/v0.1/` 起步（方法论约定的起点骨架，编号随迭代推进）；本开源仓不携带开发过程实录，骨架样貌见 `docs/planning/_template/`。

**AI 会话怎么自动接入？** 靠 AGENTS.md 自举链路，全程零人工指令：

1. `aiteam init` 在项目根生成 **AGENTS.md 接入区块**：aiteam 管理的内容只存在于 `aiteam:begin` / `aiteam:end` 标记之间（开工第一读=读 `.aiteam/onboarding.md`），文案**随版本演进**——重跑 `aiteam init` 即经标记区间安全刷新为新文案，区块外你的内容**零触碰**。同时双写 CLAUDE.md 同款区块，兼容不同客户端的读取习惯；接入细节全部落在 `.aiteam/onboarding.md`（init 播种，升级=删除后重跑 init 重播种）。
2. **zcode / Claude Code 等支持项目级 AGENTS.md 的客户端**在项目根开窗时自动读取该文件——区块接入引导会话去读 `.aiteam/onboarding.md`（服务地址与 cli.json 指引 / 身份规约 / 五核心命令 / 哨兵纪律都在其中），会话自举接入，免贴任何指令。
3. 本节只讲自举链路；onboarding.md 的变体贴法（总控版 / 执行者 A/B/C）见其文件头使用规则，具体内容以你手上版本实际生成为准。客户端不支持 AGENTS.md 或走「只用通讯」路的，贴[文首接入指令](#给-ai-会话的接入指令)即可，两条路等效。
4. 执行者窗贴 `.aiteam/onboarding.md` 对应执行者变体（总控版 / 执行者 A/B/C；两要素：**你是谁** + **听哪**），S4 开窗并行时逐窗粘贴（模板源=[_template/onboarding.md](docs/planning/_template/onboarding.md)）。

然后三步开始：

1. **开总控会话**：AI 客户端开一个窗口作为总控，首条消息贴 `.aiteam/onboarding.md`「一、总控版」全文并读 `docs/planning/methodology.md`「一、方法论段」总控补全（两段连读=完整指令；或让它读 AGENTS.md 自举）——从 S0 规划基线起步。
2. **S0~S3 立项链**：总控按[流水线总纲](docs/planning/_template/pipeline-overview.md)推进——栏目边界 → 任务立项 → PRD 冻结 → 技术设计（含两图三格式图表门禁），每个阶段冻结批走审批链。
3. **S4 开窗并行**：总纲 §3 切批次产 spec/plan → 你为执行者各开一窗（贴执行者变体并读 `docs/planning/methodology.md`「一、方法论段」执行者补全，挂哨兵待命）→ 总控信箱派工 → 多会话并行开发开始（批次审循环 + 合并序号制 + 自查解锁全在总纲里）。

方法论全貌见[流水线总纲](docs/planning/_template/pipeline-overview.md)（九章：角色契约 / 阶段总览与自治等级 / S4 编排与审循环 / 并行纪律与 VCS 适配 / 时间盒与 token 经济 / 文档元规则 / S7 归档与文档资产 / 栏目间并行 / 纪律账）与[_template 全家福](docs/planning/_template/)——任何团队可整体循用。

## 详细使用说明

### 命令族速查（按场景）

对外口径是**五核心命令**（`send` / `poll` / `ack` / `status` / `watch`）；下表按场景列出全部命令面。所有带会话语义的命令均需身份四参 `--project --column --session --role`；服务地址与 token 按[解析链](docs/安装配置.md#5-单机与多机接入)解析；五核心与 `status` / `watch` / `history` 支持 `--json` 机器可读输出。每级均可 `--help` 自助查参：`aiteam --help`（或裸 `aiteam`）列子命令总览，`aiteam <子命令> --help`（如 `aiteam send --help`）与 `aiteam <组> <动词> --help`（如 `aiteam project register --help`）看完整用法；动词组先裸 `aiteam project` / `aiteam column` 看族内动词清单。

| 命令 | 用途 | 关键 flag |
|------|------|-----------|
| **通讯（日常收发六命令）** | | |
| `send` | 发消息（定向 / 总线 / 会话对话三形态） | 目标三选一 `--to-role` / `--bus` / `--to-session`；`--to-column <栏目code>`（direct 跨栏目定向，仅与 `--to-role` 组合，缺省=发送方 `--column` 同栏）；`--level normal\|important\|block`（默认 normal）；`--body`（或 stdin 管道）；`--no-mirror` 跳过镜像双写；`--dry-run` 目标预览不发送（零网络零落库）；`--allow-new` 显式强投（目标 role 未登记时跳过 target_not_found 校验直投——确认新建此格，预派场景正路=总控先 role register） |
| `poll` | 拉取位点之后未消费消息（幂等，不推进位点——poll 只读、ack 才消费；一键=poll --ack） | `--limit`（默认 500 条分页，`--limit 0`=全量）；`--json`；`--ack`（拉到即推进位点；一键消费） |
| `ack` | 推进消费位点 + 阻断消息逐条回执（poll 只读、ack 才消费；一键=poll --ack） | `--seq` 显式推进到该序号；`--receipt <seq[,seq...]>` 回执 |
| `status` | 单栏目现场 / 全局总览（恢复现场一条命令） | 单栏目 `--project --column`；全局 `--global`；`--all` 含已注销；`--json` |
| `watch` | 信箱哨兵：命中新消息即退出（配合会话内后台任务 `&`） | `--interval`（默认 5s）；`--max-wait`（默认无限=只在有新消息时唤醒；设值后到时也会唤醒一次，退出码 6）；`--force`（单窗单发：接管同坐标哨兵/恢复场景重挂；重试与双窗会互相顶替）；`--on-hit`（命中钩子：先照打 HIT 行再执行命令行，sh -c/cmd /c 执行 10s 超时强杀，命中数据经 `AITEAM_HITS_JSON`/`AITEAM_HIT_SEQ`/`AITEAM_HIT_LEVEL`/`AITEAM_HIT_KIND` 环境变量透出，失败不影响退出码）；`--json`。断线自愈（M-67）：值守期 serve 瞬断不即死——1,2,4,5,5… 秒退避重连，窗内恢复继续侦听（stderr 断线/恢复各一行），超窗自证退出码 7；自愈窗默认 10 分钟，env `AITEAM_WATCH_HEAL_WINDOW`（Go 时长字面）可调 |
| `history` | 通用历史 / 审计查询（block 级含回执状态） | `--kind`；`--level`；`--sent-by`；`--limit`；`--json` |
| **消息撤回** | | |
| `recall` | 未消费窗口内撤回自己发的 direct/chat 消息（bus/block/receipt 不可撤） | `--seq <n>` 必填（要撤回的消息序号）；`--reason <text>` 可选（审计留痕） |
| **登记族（项目 / 栏目 / 会话 / 审计）** | | |
| `project register / update / archive / unarchive / list` | 项目登记 / 修改 / 注销 / 软删恢复（幂等）/ 查询 | 目标参数 `--code`（见[安装配置 §4.1 撞名坑](docs/安装配置.md#4-首个项目全动线)）；`--name`；`--heartbeat-timeout` 项目级失联阈值；`--all` |
| `column register / update / archive / unarchive / list` | 栏目登记 / 修改 / 注销 / 软删恢复（幂等）/ 查询 | `--project`（一参两用：身份项目=父项目）；`--column`=身份挂靠位（**须已存在**，非目标栏目）；`--code`（目标栏目，见[撞名坑](docs/安装配置.md#4-首个项目全动线)）；`--name` |
| `role register / list` | 会话格+会话窗预登记（v0.5.2 M-55 格+v0.5.3 M-58 窗：格/窗=预登记资源，总控=户籍警——声明/投递双端校验，错名错窗当场 4xx+教学句，幽灵格/野窗根治） | 身份四参一参两用=目标格域（`--role`=登记目标格角色，`--session`=绑定窗名，一格一人：同 role 至多一窗名）；重复登记幂等回显；role 格先登记后 --session 补绑同语义 |
| `session list` | 会话心跳面（在线 / 失联 + 哨兵活性） | `--project`（兼作过滤） |
| `audit` | 登记类操作留痕查询 | `--action`；`--limit` |
| **资源与调度** | | |
| `resource register / release / list` | 端口 / 账号段 / 数据段登记、释放、查询（冲突即拒） | `--type port\|account\|data`；`--value`（如 `8080`、`acct:1000-1999`）；`--note`；`--id`（释放用）；`--all` |
| `window set / list / now` | 阶段时间窗配置与「当前允许阶段」权威查询（软闸，不拦截通讯） | `--stage S4`；`--from 23:00 --to 09:00`（支持跨午夜）；`--clear` 删除该窗；`--project-level` 项目默认窗 |
| **观测与运维** | | |
| `progress` / `progress list` | 进度上报（任务收口手动层）/ 进度查询（看板同源） | `--batch`；`--task`；`--commit`；`--branch`；`--tests pass\|fail\|unknown`；`--summary`；list 支持 `--project`/`--session`/`--limit` |
| `init` | 生成方法论骨架：`.aiteam/onboarding.md` 启动指令播种 + planning 渲染件 11 + `_template/` 模板全套 21 件 + AGENTS.md/CLAUDE.md 接入区块 + `.agents/skills/` 技能包 + 进度 hook + 拓扑纪律 | `--project`；`--name`；`--no-skills`；`--vcs git\|svn`；`--topology single\|distributed`（默认 single；重跑幂等增量） |
| `backup` | 数据库在线热备 | `--out <file>` |
| `config` | `init` 生成 / 管理本地服务配置文件 | 语义见[安装配置 §3](docs/安装配置.md#3-配置与启动服务服务机上)；在当前目录生成（维护命令），放 exe 同目录才会被 serve 探测 |
| `serve` | 启动服务（首次启动自动建库建表） | `--config <path>`（缺省探测 exe 同目录 `aiteam-config.json`，无则首跑自动生成；库落 exe 同目录 `db/`） |
| `keeper` | 无人值守执行端编排器（OS 常驻进程：对 keeper.json 清单内坐标代挂哨兵+按消息命中拉起 headless AI 回合+巡检自愈；长期部署经服务托管常驻，见[keeper 部署运维专册](docs/keeper部署运维.md)） | `--config <keeper.json 路径>`（显式路径必填，无隐式缺省落点——`aiteam keeper --help` 实况） |
| `version` | 查看版本 | — |

注：`send` 发送成功输出（文本形态）为两行——`OK seq=<n> time=<服务端时间>` 行后附目标解析摘要行（`目标解析：项目 <p> 栏目 <c> → <目标格/会话>｜direct/chat/bus + level <l>`，目标解析结果可见，跨项目/跨栏目误发一眼可辨；`--dry-run` 预览即同款摘要行，发送前可先行核对）；`--json` 形态增 `resolved_target` 键（同解析面）。
注：`send` 成功后自动追加一行镜像（审计快照，git 跟踪，随项目正常提交流程走）——镜像根三态（v0.5.2 起）：`--mirror-root` 显式指定恒最高优先 > 缺省向上探测 git 根落 `<git根>/.aiteam/`（cwd 在仓库内任意子目录均可）> 未命中回落当前工作目录；镜像写失败时消息已入库，退出码 5 并在 stderr 给出待补行。
注：`--to-session` 目标会话名在项目内跨栏多行同名时（v0.4.2 起）解析取发送方所在栏行；发送方栏无同名且多行歧义 → 409 `session_ambiguous` 附候选清单（`名称@栏目` 逐行，显式优于静默）；消费视角 poll/ack 同口径。存量治理 runbook 见 `docs/dev-guide/session-ambiguity-runbook.md`。
注：**会话格预登记制**（v0.5.2 M-55）：格=预登记资源——总控 `aiteam role register` 预登记执行者格后执行者方可声明与收信；该 role 在该栏从未出现时，声明端 404 `role_not_registered`（附该栏已存在格清单+登记命令教学）、投递端 404 `target_not_found`（附 -/_ 形态近邻候选指认，如 executor-A→executor_A）；存量 sessions 历史格幂等放行（升级零打断）；`--allow-new` 为显式强投逃生（不猜不回退）。对家「各栏目自写发信脚本防错名」方案随本产品化退役（别名表形态可作 CLI wrapper 惯例保留）。

注：**会话窗预注册制**（v0.5.3 M-58，一格一人）：M-55 预登记制从 role 格贯穿到 session 行——`--session <窗名>` 绑定窗后声明端校验窗名白名单（registry.session∪sessions.name 同坐标双轨），未登记窗名 404 `session_not_registered`（附 register --session 教学句+该 role 已绑窗名提示）；登记端一格一人闸：同 role 已绑窗名时第二窗名 409 `session_window_taken`。语义=「一格一人，总控预注册，其他功能全部不能创建」（用户定案原话）；存量 sessions 历史窗名白名单放行（升级零打断）；controller 豁免收敛为空栏缝（双空栏首建放行，非空栏照判存）——窗=白名单制，换名=拦截。
注：收发闭环人肉演练动线（同机两终端各用一个会话名走通 send/poll/ack/watch 全链）见[安装配置 §4.2b](docs/安装配置.md#4-首个项目全动线)——首条演练命令即 `aiteam send … --to-role executor --level important --body "接入示例：请 poll 确认并回复"`。

Web 看板（桌面三列 / 移动两页 / 亮暗双主题）的分区详解与只读判据见[安装配置 §9](docs/安装配置.md#9-web-看板桌面三列--移动两页)。

### 退出码速查

| 码 | 语义 |
|----|------|
| 0 | 成功（watch=命中新消息） |
| 1 | 未知内部错误 |
| 2 | 参数 / 用法错误（CLI 本地校验） |
| 3 | 服务不可达 |
| 4 | 服务端拒绝（业务错误码与信息原样透传）；watch 值守中被后继顶替（force 接管或死行换代）同走本码 |
| 5 | 镜像写失败（send，消息已入库；stderr 给出待补行）；watch=活哨兵在岗退让（M-53，零动作勿重挂） |
| 6 | watch 到期未命中（非错误，`--max-wait` 到时） |
| 7 | watch 自愈窗耗尽自证退出（serve 断线超窗，M-67；按 stderr 语义句处置） |

### 常见问题

- **哨兵要带 `--max-wait` 吗？** 默认**不带**——哨兵=**传呼机**（无限等，有人送信才响，退出码 0），配合**哨兵常挂**纪律（响铃→poll 读信→按 level 分级响应→立即重挂）实现全时段秒级收信，这是日常形态——**哨兵常挂（消费端适配前置）**：干活中也挂——值守与工作并行，不因开工而摘哨；**挂法前提=命中有会反应的消费端**（宿主后台任务退出通知/人在终端/--on-hit 钩子），无消费端的分离式挂法（无人读的日志/nohup）=**哑炮**，禁用。**--force 单窗单发**：重挂/接管只发一次，重试/双窗/宿主任务重启再挂会互相顶替（被顶替方 poll 404 退位，自诊断指认现持有者）；哨兵值守是静默零 token 的正路，宿主定时器属兜底形态非必要不挂。**断线自愈（M-67）**：watch 对 serve 瞬断（重启窗/网络抖动/反代 5xx）不即死——自愈窗内退避重连，恢复后继续侦听零语义退出；超窗自证退出码 7（stderr 带处置指引：keeper 管辖零动作/未管辖先探活再重挂一次）。`--max-wait` 是**闹钟**（到时也响一次，退出码 6，非错误）：仅作没有消息事件可用的临时自查场景的故障兜底件——**值守哲学：流转纯事件驱动，若日常运转依赖闹钟推动，说明消息链有断点，该修系统而不是调闹钟**。系统健康巡检交给 `scripts/watchdog.sh`（进程级，不唤醒会话，异常经消息链报告 controller）。**keeper 管辖坐标分界**：坐标已入 keeper 管辖时哨兵由 keeper 进程代挂、补挂归 keeper——AI 禁动哨兵（禁挂/禁 `--force`/禁杀），本条整体为未管辖坐标纪律（判定=工作区 `.aiteam/keeper-managed.json` 声明文件，判定表详见[keeper 部署运维](docs/keeper部署运维.md)）。
- 操作面常见问题（register 撞名坑 / 空库首建 404 / 自举 409 / `send` 退出码 5 / 多执行者角色格 / `.agents/skills/` 升级 / 服务不可达 / 发错撤回）见[安装配置 §10](docs/安装配置.md#10-常见问题操作面)；keeper 面常见问题见[keeper 部署运维 §六](docs/keeper部署运维.md#六常见问题keeper-面)。

## aiteam MCP server：四命令挂进一切 MCP 宿主（v0.5.2 起）

`aiteam mcp` 把 aiteam 四命令变成宿主的**四个原生 MCP 工具**（`aiteam_send` / `aiteam_poll` / `aiteam_ack` / `aiteam_status`，与 `send` / `poll` / `ack` / `status` 同源同语义）——任何支持 MCP（Model Context Protocol）的宿主（zcode / Claude Code / Cursor / …）无需贴接入指令即可原生调用通讯面。stdio 传输：宿主 spawn 子进程，stdin/stdout 逐行 JSON-RPC，进程生命周期随宿主会话（stdin 关闭即自然退场）。

挂载命令完整形态（身份四参**可选**=启动默认身份；v0.5.3 起推荐裸形态 `aiteam mcp`——身份绑定机制自动加载，见下）：

```text
aiteam mcp [--project <项目code> --column <栏目号> --session <会话名> --role <角色>] [--server <服务地址>] [--token <令牌>]
```

- **身份绑定机制（v0.5.3 M-60，自动加载正路）**：身份四参降格为「一次性声明+服务端绑定」——首次调用显式传四参成功一次即服务端自动绑定该窗，此后该窗全通道自动加载零传参零记忆（serve 按窗凭据〔宿主会话 id〕解析绑定表回填身份）；每次工具结果尾行 `identity=<项目>/<栏目>/<会话>/<角色> (bound|declared)` 回显所用身份（回显不对=显式传一次纠正即重绑）；CLI 五命令（send/poll/ack/status/watch）同机制——窗内裸跑零四参自动加载（env `ZCODE_SESSION_ID` 窗凭据），无窗凭据环境（keeper/裸终端）显式传恒可用。机制/双闸/退役清单详见[keeper 部署运维 §十四](docs/keeper部署运维.md#十四身份绑定运维m-60v053-起)。
- **身份默认值机制（兼容形态）**：启动四参即工具缺省身份（单份默认——多窗同进程会误绑，属退役面；Phase B manifest 清除后裸形态+自动加载为唯一正路）；一格一人纪律照旧，同工作区多坐标=挂多个 server 条目（条目名各异、身份四参各异，每坐标一实例）。
- **错名双端校验同受益**（v0.5.2 M-55）：`aiteam_send` 走同一 serve 投递端校验——目标 role 未登记同样 404 `target_not_found`+近邻候选，CLI/MCP 两形态同防错名（插件零改动自动生效）。
- **边界**：`watch` 哨兵不做工具（值守仍走 CLI）；MCP 工具面不写本地镜像（等价 `--no-mirror`）；serve 地址与 token 解析链同 CLI（显式 flag 优先，缺省走 `.aiteam/cli.json` 查找链）；错误分层：协议级 `-32602`=参数面本地校验（零网络），工具结果 `isError:true`=serve 拒绝/不可达（文案与 CLI 同源透传）。运维面（部署要点/常见故障速查）见[keeper 部署运维 §十一](docs/keeper部署运维.md#十一mcp-server-运维宿主挂载形态v052-起)。

### zcode（`.zcode/config.json` 项目级或 `~/.zcode/cli/config.json` 用户级，键形 `mcp.servers`）

```json
{
  "mcp": {
    "servers": {
      "aiteam": {
        "type": "stdio",
        "command": "<aiteam 安装根>\\aiteam.exe",
        "args": ["mcp", "--project", "proj-a", "--column", "05", "--session", "zcode-main", "--role", "executor"]
      }
    }
  }
}
```

注：zcode 的 server schema **严格**（未知键整条丢弃）；配置文件**不展开** `~` 与 `${…}`——`command` 一律写绝对路径；另有同 scope 兼容回落位 `<repo>/.agents/mcp.json`（顶层键形 `mcpServers`，仅当该 scope 的 `.zcode` 未定义任何 MCP server 时生效）。

### Claude Code（项目根 `.mcp.json`；Claude Desktop 为 `claude_desktop_config.json`，键形 `mcpServers`）

```json
{
  "mcpServers": {
    "aiteam": {
      "command": "aiteam",
      "args": ["mcp", "--project", "proj-a", "--column", "05", "--session", "claude-main", "--role", "executor"]
    }
  }
}
```

注：`command` 不在 PATH 时改绝对路径（默认安装位 `~/.aiteam/aiteam`，Windows 为 `aiteam.exe`）。

### Cursor（`~/.cursor/mcp.json` 全局或项目 `.cursor/mcp.json`，同键形 `mcpServers`）

```json
{
  "mcpServers": {
    "aiteam": {
      "command": "aiteam",
      "args": ["mcp", "--project", "proj-a", "--column", "05", "--session", "cursor-main", "--role", "executor"]
    }
  }
}
```

## aiteam zcode 插件：面板+工具两合一一键安装（v0.5.2 Phase 3 起）

不想手写挂载配置？本仓 `plugins/` 目录是 **zcode 本地插件市场**：装 `aiteam` 插件一步到位——**四个信箱工具挂进宿主 + 桌面侧栏面板**（板上态/信箱/事件流三分区+keeper 占位，数据经面板专用 app-only 工具族 `aiteam_panel_*` 拉取，模型不可见）+三件闲时契约技能；一键卸载即回滚（安装位零写入，产物全落宿主插件目录与市场注册文件）。插件包=纯配置壳：面板 HTML 以 go:embed 编入 aiteam 二进制，能力全在二进制侧——**桌面实测前提=先换含 Phase 2/3 构建件的 aiteam**（生产件 v0.5.1 无 `mcp` 子命令与资源面，装后工具与面板均不可用）。

### 安装动线（本地 marketplace；UI 步骤=用户侧动作）

桌面：**插件市场 → 添加 → 添加插件市场**（粘贴本仓 `plugins/` 目录绝对路径）→ 选 `aiteam-local` 市场 → `aiteam` 插件 → **安装** → 做完[装后必配](#装后必配不配则-server-启动退-2工具与面板均不可用) → **重启桌面实例生效**。偏好命令行则用全动线（`<marketplace-id>` 以 `marketplace add` 回显为准；uninstall 非交互必带 `--force`；`--scope` 参数实测仅校验拼写）：

```text
zcode plugins marketplace add <本仓 plugins/ 目录绝对路径> --scope user   # 添加本地市场
zcode plugins install aiteam@<marketplace-id> --scope user               # 安装
zcode plugins enable aiteam@<marketplace-id>                             # 启用
zcode plugins list --json                                                # 查看装态
zcode plugins update aiteam@<marketplace-id>                             # 更新
zcode plugins uninstall aiteam@<marketplace-id> --force                  # 卸载=回滚
```

更新动线：改插件源码 → **同步升 manifest version 与市场条目 version 两处**（不一致=装后版本幻影）→ 市场页「刷新该市场」→ 插件详情「更新」→ 重启生效——**源码不是热加载**：刷新只更新市场清单，更新才换副本，重启才生效。更新/卸载/清理面/排障详见[keeper 部署运维 §十二](docs/keeper部署运维.md#十二zcode-插件运维面板工具两合一件v052-phase-3-起)。

### 装后必配（不配则 server 启动退 2——工具与面板均不可用）

- **必配项**：身份四参（project/column/session/role，缺任一=启动退 2 不起环，不存在工具级回落）+`aiteam_bin` **绝对路径**（Windows 形如 `<aiteam 安装根>\aiteam.exe`——默认值 `aiteam` 走桌面进程 PATH 通常不可用；插件 MCP 命令直接 spawn 不经 shell，`~` 不展开）。
- **录入位**：桌面「设置→插件→详情 Advanced」（scope 分 user/workspace——多工作区各身份走 workspace scope，见下节）。
- **serve 地址与令牌**：`serve_url`/`serve_token` 置空即走 `AITEAM_SERVER`/`AITEAM_TOKEN` 环境变量链（与 CLI/hooks 同源）；`serve_token` 为敏感键——敏感值唯一合法 sink=env 面/宿主 secrets 存储，manifest args 不带 token（显式 flag 会压掉环境链，故走 env 注入）。
- userConfig 七键（`aiteam_bin`/`serve_url`/`serve_token`/身份四参）**全声明 default**（空串合法）——宿主对被引用键缺默认值即丢 server，七键齐 default 才有上面的「置空回落」行为。

### 多窗多身份与进程模型

- **进程模型=每会话一个 aiteam mcp 进程**（manifest 无 isolation 键——该键仅官方市场插件生效，第三方默认 session 隔离）；user scope 安装对本机**所有工作区**生效=**每窗同身份**（同一份配置），同身份多窗并发=「一格一人」冲突面（心跳混流风险）。
- **多身份并存=workspace scope 多实例**：装一次插件，「设置→插件→详情 Advanced」按 workspace scope 给各工作区配各的身份（不同 session 名）——一格一人纪律照旧，禁同格双窗双消费者。
- **只装一路**：已装插件勿再手挂 `mcp.servers.aiteam`（双份同名工具并存）；插件面异常时的宿主手挂兜底见上文 MCP 节三家样例——**兜底只覆盖工具面**（面板 HTML 由插件 server 供出，server 被丢即无面板）。

### 预期管理（v1 边界）

- **桌面实测为批后项**（真实加载面/安装 UI/面板目检=用户侧动作），且前提=先换含 T2/T3 构建件的 aiteam（见上）；agent 不代做 UI 步骤。
- **hooks 随插件自带（v0.5.3 Phase B 起）**：Stop 心跳上报+PostToolUse 动作观测经 wrapper 调 `aiteam hook`——身份=绑定表自动解析+显式传回落（用户零手编零身份参数）；wrapper 二进制探测链 AITEAM_BIN→~/.aiteam/aiteam→PATH，无 aiteam 静默 exit 0 恒不阻塞宿主。装插件/改 hook 配置后**重启会话生效**（宿主启动时快照 hooks 配置）。未装插件的值守仍走 CLI/手配通道（见[keeper 部署运维 §十四](docs/keeper部署运维.md#十四身份绑定运维m-60v053-起)）。
- **面板 keeper 区块=占位**「候 keeper 复活」（runs 查询端点未做）；MCP server 空闲 30s 回收随宿主——会话关=面板停刷新，重开自愈，非缺陷。
- manifest 无 hooks/isolation 键；UNSUPPORTED 四字段（channels/lspServers/outputStyles/settings）不使用；init 用户的工作区技能副本遮蔽插件三件技能（优先级 user>workspace>plugin，冗余无害）。

## 文档地图

| 入口 | 读者 | 用途 |
|---|---|---|
| [README](README.md)（本页） | 所有访客 | 门面：核心能力 / 适用场景 / 第一次用分流 / AI 接入指令 / 命令速查与退出码 |
| [docs/安装配置.md](docs/安装配置.md) | 部署配置的人类 | 从零到首个项目跑通的一步步手册：安装 / 起服务 / 登记动线 / 运维四件事 / 卸载清单 / 服务自启 / 看板详解 / 操作面 FAQ |
| [docs/keeper部署运维.md](docs/keeper部署运维.md) | keeper 部署运维者 | 无人值守执行端专册：keeper.json 字段全集 / 原生服务动词（install/uninstall-service）与服务自愈演练 / 编排纪律四条 / 与哨兵共存渐进迁移 / keeper FAQ |
| [docs/接入指南.md](docs/接入指南.md) | 接入方与运维 | 多机多客户端部署与接入详解：服务部署 / 配置字段表 / token / CLI 接入 / 双客户端示例 / 会话编制 / 备份与故障语义 |
| [.aiteam/onboarding.md](.aiteam/onboarding.md) | 参与本仓开发的 AI 会话 | 开工第一读（服务地址 / 身份四参 / 五命令 / 哨兵纪律；你自己的项目里由 `aiteam init` 播种同位文件） |

方法论模板与总纲的入口见[「在你的项目里启用这套开发方法论」](#在你的项目里启用这套开发方法论)节内链接。

## 贡献

欢迎 issue 与 PR——提交前请读 [CONTRIBUTING.md](CONTRIBUTING.md)（贡献流程 / 开发环境与验证 / 提交前双闸说明）。

## 协议

本项目以 [MIT](LICENSE) 协议开源发布。软件按「现状」提供，不含任何明示或默示担保（含适销性、特定用途适用性与不侵权担保）；因使用或无法使用本软件产生的任何索赔、损害或其他责任，由使用者自行承担。完整协议文本见 [LICENSE](LICENSE)。
