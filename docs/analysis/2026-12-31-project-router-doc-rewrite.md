# 2026-12-31 Project Router 文档重定向核验

## 范围

派发基线为 `28530643ba17abc03f34962eb075498441b374c4`。初稿 `05052956` 后的修订已纳入 `task-322` 的 `ecfb9f24d`。本轮从修订版另开 `docs/router-baseline-1231` 校订，不在原执行者工作树写入。以下按派发基线列出完整交付范围。

| 文件 | 调整与保留理由 |
|---|---|
| `docs/project-router.md` | 重写产品主文，给出项目/任务/执行者/成果关系、今日使用、角色授权、现状与目标、恢复边界和量化验收；保留旧锚点、全系统状态原则和 R01–R19 原编号追溯 |
| `docs/plans/2026-12-23-task-lifecycle.md` | 替换过期的当前摘要为 P0–P5 路线；旧顶层裁决/依据与后续实施记录原文均收在明确标注的历史部分；更正 #321 来源 |
| `docs/analysis/2026-12-27-project-router-tools.md` | 新增基线源码契约、三套工具面与测试映射、当前入口与目标操作映射、失败/恢复和性能比较；原矩阵保留并标出旧工具清单混写 |
| `docs/features/conversation-driven-tasks.md` | 更新普通用户建卡、原卡继续、状态和 CLI 使用口径；将完整历史分页注明为 P1 目标 |
| `README.md`, `README.zh.md` | 更正任务入口简介并指向中英文核心说明 |
| `docs/architecture.md` | 修正 Task/Router/Workflow 生命周期摘要，补内部执行层继续承担的恢复护栏 |
| `docs/plans/2026-12-28-project-router-task-management.md` | 加 12 月 31 日阶段归属，保留原专项样本、勾选和证据 |
| `docs/plans/2026-12-29-ordinary-task-execution.md` | 对齐 P2 与默认单 Worker/用户选择保持不变的要求 |
| `docs/analysis/2026-12-23-router-lifecycle-current-state.md` | 将 12 月观察数字和旧阶段顺序明确标成历史定位证据，链接到现行 P0–P5 |
| 本核验记录 | 留下覆盖范围、口径更正、来源映射、可复现命令及未验证项 |
| `docs/upstream-customizations.yaml` | 将本核验记录和普通 Router、项目回合、CLI 三套 surface 验证入口钉入既有 G-WUV 登记，满足 `check-upstream` 的 delta 覆盖要求 |

未改运行时提示、Skill、产品代码、测试、golden、部署材料、历史归档或原始 trace。沿用 G-WUV。清单仅新增 10 行，包含 2 个文件、4 项测试和 4 个锚点。

## 主要口径更正

| 旧说法/混淆 | 本次口径 |
|---|---|
| 每条普通任务留言先由 Router 选择 Workflow 或直答 | 普通 Task 默认由一个 Worker 直接执行；Router 负责项目级目标、接续、查证、合理分工和交付 |
| Task 等同 Workflow/Runflow 容器，用户需要管理节点和 revision | Task 是工作目标及其完整历史/成果聚合；Run/Node/版本留在执行、诊断和恢复层 |
| 工具注册、隔离测试或本机帮助意味着线上可用 | 分开标注源码基线、历史/隔离证据、线上已核实和目标设计；本次没有线上核验 |
| 受理/排队可代表送达或执行 | 分开记录受理、送达、启动、执行、完成、验收和实际部署生效 |
| “返修”都需要重新派工 | 按补证、工具故障、真实缺陷、风险独审和新事实分类；优先原卡/Session，未知回执不重放 |

## 方案映射和现状来源

- P0 复用观察、收件、动作与恢复收据；目标是变化接续、无变化休眠、未知不重放、独立任务互不堵。#321 的结算接续调查在 `docs/analysis/project-router-followthrough-loop.md`，并引用 #304 的结算/节点事实；#315 是阶段交付与整卡终态回执对账线索。均是历史证据，不是连续文档修订样本。
- P1 复用 `project_inspect`、任务/Run/Node/event/receipt/acceptance/worktree 读口和工作台；目标为项目全景、单卡聚合、完整分页历史及性能基线。
- P2 复用 `ordinary_launch`、`activity_service_dispatch`、`workflow_builtin` 和持久执行记录；普通任务单 Worker，Workflow 只用于用户显式选择或复杂编排，UI 隐藏 Run/Node/revision 管理。
- P3 区分普通 Router `router_surface.json`、项目实际绑定 `project_router_surface.json` 与 CLI `surface_inventory.json` 三套 golden 和测试；以 `router_tools_specs.go`、项目原生工具为入口，按对象/意图组织、兼容旧入口并逐项回执。
- P4 复用 Harness 文件/搜索/Shell/Git/Browser、项目 Skills、peer 与 `project_native_intake`；真实 Browser 隔离、跨节点和跨项目写权限仍需端到端验证。
- P5 复用 `project_exec_gate`、审批、复核和收尾存储；分风险裁决，验收、完成、归档、合入、部署和生效分别留证。

源码定位在本地基线 `28530643`；命令帮助来自当前本机安装 `mindfs`，不代表其他节点版本。源代码路径、CLI 参数、golden 和证据边界在 [工具矩阵](2026-12-27-project-router-tools.md) 具体列出。

## 原对话复核与后续裁决

按项目主对话的运行时消息序号区分用户原话和方案建议。以下序号用于定位讨论，不代表项目收件号，也不赋予执行权限。

| 依据 | 落到文档的要求 |
|---|---|
| 用户 1073、1079，讨论 1080 | 一次交代后持续跟进。省去没有价值的盘点，机械汇总交给程序，价值判断留给负责人 |
| 用户 1077，讨论 1078、1088，接续时的用户裁决 | 同账户 Router 可直接跨项目操作。Worker 只主动联系本项目 Router，可以回信。目录外资源先经本项目 Router 同意 |
| 用户 1081、1083、1085/1087、1089，方案 1090 | 恢复完整路线，补全操作命名、全景与历史；降级 Workflow，隐藏日常 Run 参数，保留执行记录。优先验证 Harness 与项目 Skill |
| 用户 1091、1093、1097、1103、1105、1107 | 文档改写同时是一次负责人能力试验。必须查原会话、实际执行者与独审现场，不能以任务头或定时器证明接续 |
| 接续时的后续裁决 | 工具调用无固定降幅。按同样本比较等待、成本、人工介入和交付正确性 |

## 接续校订与复验

- 保留 `28530643` 中普通会话向异地原卡转交正文的用法，区分 Worker 报告、项目审阅回复和 P4 目标。把现有角色和原卡命令移回使用指南。例外收口与正常验收分开记录。
- P0 区分两种缺口。#321 的逐项消费修订在 `6ddb34593`，#323 的新实例巡检在 `bf8e7d230`。校订时本地 `main` 为 `71b03b868`，仅包含后者。两者都不能由本次文档复验推断为已经共同上线。
- 对 11 份 Markdown 的本地相对链接及锚点逐一核对。对长计划自“接管与退役验收”起的正文、工具矩阵历史原文、R01–R19 逐项比对原版本。对完整清单逐行比对，原有行顺序及内容保留。此处的历史一致性检查不构成对历史结论的重新验收。
- 后续复核请固定文档提交，先用 `git diff --stat 28530643 HEAD` 确认 12 文件，再按文件查看 `git diff 28530643 HEAD -- 路径`。大文件按字节偏移读到末页，记录总长度、已读范围和最终版本。任何缺页都保留为未核范围。

在本轮隔离分支执行以下测试，逐项检查 JSON 结果。四个包均通过，九个指定的顶层用例全部实际执行。

```sh
go test -p 1 -count=1 -json -run '^Test(RouterToolSurfaceMatchesGolden|ProjectDialogActualBindingsAdmission|ProjectRouterWireTools|SurfaceInventoryMatchesGolden|ManagedChatInstructionReachesProjectMain|ProjectPeerStatusViaPrimaryReceipt|CLITaskMessageByNumberTargetsExactCard|ProjectWakeLateTurnToAction|ProjectScheduledRunReplaced)$' ./server/internal/kanban ./server/internal/api ./server/internal/agent/codex ./cli/cmd
```

### 原对话校订后的专项复验

按独立审阅发现的两处现状错误，区分 `project_control_run` 的答题和节点留言，区分当前项目建卡、跨节点建卡和跨项目原卡留言。以下七项各自通过，其中跨节点收据用例与上面的九项重复。

```sh
go test -p 1 -count=1 -run '^Test(ProjectRunControlBoundQuestion|ControlReceiptOriginalAnswer)$' -v ./server/internal/kanban
go test -p 1 -count=1 -run '^Test(CLIProject|ProjectPeerCommands|ProjectPeerStatusViaPrimaryReceipt|ProjectPeerForwardOwner|TaskCreateReportsPendingProjectHandoff)$' -json ./cli/cmd ./server/internal/api
```

## 原候选核验命令与原始结果

以下保留 `task-322` 候选中已有的记录。耗时和覆盖数属于当时的工作树。

链接检查覆盖本次改动的 11 份 Markdown（含本核验记录），检查相对目标文件和本次引用的锚点：

```text
checked 11 documents
all relative links and anchors resolved
```

格式与工具面门禁：

```text
$ git diff --check
(exit 0; no output)

$ go test ./server/internal/kanban -run '^TestRouterToolSurfaceMatchesGolden$' -count=1
$ go test ./server/internal/api -run '^TestProjectDialogActualBindingsAdmission$' -count=1
$ go test ./server/internal/agent/codex -run '^TestProjectRouterWireTools$' -count=1
ok  	mindfs/server/internal/kanban	0.345s
ok  	mindfs/server/internal/api	0.798s
ok  	mindfs/server/internal/agent/codex	0.005s

$ go test ./cli/cmd -run '^TestSurfaceInventoryMatchesGolden$' -count=1
ok  	mindfs/cli/cmd	0.019s

$ make check-upstream
go run ./scripts/check-upstream
· baseline = 9ab957221ee275820e7990017d9283f9fff16509（upstream/main）· 687 组
✓ 全部通过：5344 个 delta 文件被 687 组完整覆盖
```

本机 CLI help 的任务契约原行：

```text
usage:
  mindfs task create <输入...> [--name <N>] [--agent <A>] [--model <M>] [--effort <E>] [--defer] [--worktree] [--workflow-choice <C>] [--workflow-version-id <V>]
普通建卡使用结构化选择，默认派给单个 Worker；显式项目任务由 mindfs project create-task 规划。
```

本机项目 CLI help 的项目建卡原行：

```text
mindfs project create-task --root <id> [--node <node> [--task-key <id>]] [--name <名称>] [--worktree] <任务要求...>
跨节点建卡使用稳定的 --task-key，重试请保留原值。
若返回 project_handoff_pending，请核对原任务的执行状态，不要重建。
```

## 未验证项

- 本轮只读核对任务快照和本机版本。未在真实节点验证 P0–P5 的端到端行为。
- 没有实现系统代码，因此 P0–P5 目标行为不是本次代码验收结果。实现责任归属仍待用户决定。
- 真实跨节点/跨项目回信、隔离 Browser 与项目 Skills、批量逐项回执、压缩恢复和统一同场性能数字均待实施/待测。性能表明确标为待测。
- 未跑 Go 和前端全量套件，未重放现场任务。文档校验不代表原卡独审通过或负责人能力验收完成。
