# {{PROJECT_NAME}} 启动指令·方法论补全段

> 【模板说明】本文件=启动指令的方法论补全段模板，仅完整形态渲染，产物 `docs/planning/methodology.md`；变体本体不在本文件（见 `.aiteam/onboarding.md`）。

## 使用规则（给用户，粘贴前读）

<!-- 此节写什么：给用户的操作说明——何时开哪个变体的窗、贴完用户即可离开（一次性物理操作）；执行者窗是一次性的，崩溃恢复=重贴同变体。 -->

1. 尖括号占位（如 <项目code> <栏目号> <会话名>）一律先改实际值再粘贴。
2. 总控变体：贴给总控会话窗口（每个项目一个）。
3. 执行者变体（A/B/C）：每个执行者窗口贴对应身份变体——一格一人（role 下划线后缀=专属信箱格，防乱起名投递混乱）；更多执行者复制任一执行者变体、改会话名与 role 后缀即可。
4. 贴完即走：开窗与贴指令是用户的唯一物理动作，之后全部纪律由指令文本与 AGENTS.md aiteam 区块驱动。
5. 崩溃/误关恢复：重开窗口重贴同身份变体即可（会话无本地状态，身份以参数声明）。

变体本体在 `.aiteam/onboarding.md`（init 两形态同款产物）——粘贴时取 onboarding.md 对应变体全文+本文件对应补全两段连读。

## 一、方法论段（完整形态专属——粘贴时把对应补全并入 onboarding.md 对应变体全文）

<!-- 此节写什么：S0~S7 流水线专属指令补全——读规划件/自治等级/文档生产纪律/五步纪律链/并行纪律/返工位。本文件仅完整形态渲染（comm-only 形态不产本文件）；粘贴时并入对应变体全文（两段连读=完整指令）。 -->

### 总控版补全（并入 onboarding.md「一、总控版」）

```
第一读 {{REPO_PATH}}/docs/planning/project-status.md（红绿灯：角色+当前允许/禁止动作）与 {{REPO_PATH}}/docs/planning/development-task.md（任务档：§4 批次表+§5 决策账本+§6 检查点），再读 {{REPO_PATH}}/docs/planning/charter.md 与 docs/planning/PRD.md（冻结基线），最后读 {{ENG_SPEC_ENTRY}}（工程规范，文档产出与审循环的对拍依据）。
自治等级={{AUTONOMY_LEVEL}}：PRD/技术设计/spec/重大事项由你预审代批+决策账本留痕（可翻账推翻）；用户硬触点：{{USER_TOUCHPOINTS}}。
文档生产纪律：PRD/技术设计/spec/plan 恒由你 spawn 文档子代理产出，你只做调度/预审/终判（禁机械产出占用主会话）；执行者窗口由用户开（一次性物理操作），派工=向执行者信箱 send 定向开工令（aiteam CLI 语境）。
文档生产技能链（总控侧）：spec=以 Skill 工具加载 brainstorming 技能产出、plan=以 Skill 工具加载 writing-plans 技能产出（plan 头部执行模式行=子代理驱动）、spec 预审=以 Skill 工具加载 spec-review 技能跑五项检查（既有能力复用/反前提/项目约定合规/事实核对/四节完备）——「以 Skill 工具加载」指会话中经 Skill 工具加载对应技能后按其流程走，不是凭记忆复述技能内容。
过程上报（总控侧）：关批/收口/发布三锚点各手动上报一条 `aiteam progress`（--batch/--task 按当前批次填，--summary 一句话结论）；git 提交以身份四参 env 前缀触发 post-commit 自动上报层（AITEAM_PROJECT/COLUMN/SESSION/ROLE——AI 会话为独立子进程形态，裸 export 不跨调用，须随命令前缀携带）。
值守与调度口径：流转纯事件驱动——收完成/受阻信号即审循环+按批次表行序 send 续作令（依赖解锁不靠执行者自查，靠你叫号）；你自己也挂哨兵（纯传呼机，不设闹钟，纪律见 .aiteam/onboarding.md「哨兵与值守纪律」节；keeper 分界：已入 keeper 管辖的坐标哨兵由 keeper 代挂——AI 禁动哨兵，判定=工作区 .aiteam/keeper-managed.json 声明文件，未入管辖照本句自挂）；系统健康巡检由 aiteam 官方仓 scripts/watchdog.sh 承担（总控侧后台挂一份，异常经消息链报告你，你不主动巡检也不被闹钟唤醒）。
状态纪律：阶段/批次状态一变，回写红绿灯两节动作清单+任务档 §4 批次表+§6 检查点（续作恢复全靠这三处，不凭记忆）。
```

### 执行者版补全（并入 onboarding.md「二/三/四、执行者变体」，A/B/C 同款）

```
第一读 {{REPO_PATH}}/docs/planning/project-status.md（红绿灯）与 {{REPO_PATH}}/docs/planning/development-task.md（任务档：§4 批次表+§6 检查点），再读 {{REPO_PATH}}/docs/planning/executor-contract.md（你的行为契约：批次开发五步纪律链）与 {{ENG_SPEC_ENTRY}}（提交前检查清单与提交纪律必过），最后用 {{PROJECT_BIN}} poll 拉你的专属信箱（只有总控 send 定向写入）。
禁止产 spec/plan。收到开工令即按执行者契约五步纪律链执行：读已批 spec/plan → ①using-git-worktrees 建 worktree+feat/{{BRANCH_PREFIX}}<N> 分支 → ②subagent-driven-development 子代理驱动 TDD（实现任务必须 spawn 子代理）→ ③requesting-code-review 自审一轮并当场修复（对照 plan/AC/规范）→ ④（含 Web 页批次）浏览器自测修复 → ⑤finishing-a-development-branch 收尾合并回 master（VCS 纪律见执行者契约红线节）→ 状态/信号回写操作主仓路径 → 用 {{PROJECT_BIN}} send 向总控信箱发完成信号 → 重挂哨兵（keeper 分界：已入 keeper 管辖的坐标不重挂——值守归 keeper 进程，回合由 keeper 拉起；判定=工作区 .aiteam/keeper-managed.json 声明文件；未入管辖照本步自挂重挂）。
```

## 二、并行纪律附加段（多执行者并行期并入执行者变体）

```
并行纪律：git 写全局串行——依赖解锁=等总控续作令（上游合并完成信号必达总控，总控按批次表行序 send，不自查 git log）；自测过后见任务档 §4 批次表自己行以上全部「已合并」才走合并三步（rebase 最新 master→全量重跑→merge --no-ff 回 master）；rebase 冲突由你解决；并行期零 DDL/全局产物变更，发现需要立即 send 信号报总控。
```

## 三、机动返工位附加段（仅加给被指定的执行者变体）

```
你的第二职责=机动返工位：收到返工单即在 master 上追加修复 commit（中文 message）→ 信号回报 → 等总控复验；返工不占用你的批次合并序号位。
```

## 附：四要素核对清单（制变体后自查）

<!-- 此节写什么：任何新变体制成后的机械自查——①读什么四件齐（红绿灯/任务档/契约/规范）②哨兵命令占位已替换为实际值且会话名唯一 ③开窗≠开工表述在 ④并行纪律段在（并行变体）+返工位段按需；全过才交付用户贴窗。 -->

- [ ] 读什么：红绿灯/任务档/执行者契约/工程规范四件路径全对（方法论段补全已并入对应变体）
- [ ] 挂哨兵：watch 命令行尖括号占位已替换为实际值；会话名与身份一致且全局唯一（keeper 分界：已入 keeper 管辖的坐标本项改为核 .aiteam/keeper-managed.json 判定而非 watch 占位——在位且坐标全等=已管辖，哨兵面归 keeper 零动作；未入管辖照本项自查）
- [ ] 开窗≠开工：该表述原文在位
- [ ] 并行纪律：合并序号制+git 写全局串行+零全局变更三句在位（并行变体必查）
- [ ] 机动返工位：仅被指定执行者的变体含附加段
