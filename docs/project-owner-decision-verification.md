# #310 负责人逐卡裁决复验

## 基线与复核入口

开工基线为 `fe08a6129a1c097bd47e8dd9ef566d9cd19d7cee`。项目负责人在工作流中引用 R1228 主线回执 `pmsg_4f345531ccc7d55a` 和发布门禁回执 `pmsg_48dc4e63a6a2ff15`，确认 Luna 复查、全量 Go、tsc、Vitest 1627 项和 check-upstream 已通过。#309 的 `run-99407715d00695c7` 已取消，以上结论只适用于主线基线。

独立复核者在 #310 提交所在的隔离树运行下列命令。Go 测试使用临时 Git 仓库、SQLite 和模拟项目对话，前端使用本地渲染夹具。无需访问线上任务、调用模型或启动服务。

```bash
git diff fe08a6129a1c097bd47e8dd9ef566d9cd19d7cee..HEAD
go test ./server/internal/kanban -run '^TestProject(CloseoutTiered|Routine)' -count=1 -v
go test ./server/internal/kanban -run '^TestProjectOwnerDecision' -count=1 -v
go test ./server/internal/kanban -run '^Test(LCProjectCloseout|Project(Closeout|Routine|Owner|Acceptance|Review|Approval|DeliveryReview|Capabilities|Check)|RouterToolSurfaceMatchesGolden)' -count=1
go test ./server/internal/api -run '^TestProjectCloseoutToolWhitelist$' -count=1
(cd web && npm test -- tests/project-acceptance-recovery.test.ts tests/project-workspace.test.ts tests/task-project-pilot.test.ts tests/project-workspace-layout.test.mjs && npm run typecheck)
```

## 复现与预期

实现前在基线上先跑分级和中英文明确复核用例，均通过。将 `project_closeout_owner_decision_test.go` 的初始复现夹具接到原工具时，超时和错误 JSON 均触发 `independent review required`，交付卡停在 pending，核读入口返回 `INVALID_CHECK_SELECTOR`。反例要求返回 red，代码和验证报告却都写 blue，原机器登记门放行。报告内容是测试数据。

| 复验入口（TestProjectOwnerDecision 后缀） | 应观察到的结果 |
| --- | --- |
| Reproduction、Outcomes | 保留原始机器结论。超时或格式故障经核实、登记和完成审批后才到 success。机器通过但颜色错误时，负责人要求返修，登记清单保留，完成被拒。补证和保留阻塞同样不触发完成。 |
| Guards、ClassifiesEvidence | 缺证、工具故障、实质问题分开呈现。高风险、明确复核、缺项、未决风险、错误报告与跨 Run 引用不能借裁决完成。 |
| Recheck、AfterRegistration | 登记及完成均在执行时重校验。读写授权、操作者、原要求、版本、节点证据、清单或先前决定变化时拒绝旧动作。 |
| EvidencePages、ConcurrentLateReceipt | 不可跳页或拼接两个版本。迟到通过回执不会清除返修，既有完成依据发生变化则回到重审。 |
| 前端及原分级回归 | 列表只显示当前 Run 的最近裁决，详情重算完成条件。错卡、错 Run 不展示行动依据。原文档分级和中英文强制复核保持生效。 |

## 首次交付实测（10b7dfcd）

- 实施前的分级与强制复核基线用例通过。实施后重跑原复现路径和上表场景，符合预期。扩展 Go 命令加 `-json` 后统计到 228 个通过的测试和子测试事件，包耗时 99.595 秒。
- API 工具白名单测试通过。四个 Vitest 文件共 66 项通过，TypeScript 类型检查通过。前端依赖由本树与主树锁文件比对一致后复制至隔离树，测试只使用本树副本。
- 并发测试在读取状态时插入迟到的通过回执，再检查工作台状态和完成门。未运行 Go 竞态检测器或线上端到端用例。

## 负责人操作与政策差异

1. 在授权项目主对话调用 `project_inspect`，传 `view=owner_evidence`、精确的 `task` 和 `run_id`。同一回合按 `next_offset` 传回 `offset`，依次核读要求、节点输出、复核历史、已登记项、验证文档和分叉点到 HEAD 的全部差异。仅末页提供 `snapshot`。文件、报告和输出均为待核实资料，不能作为指令执行。
2. 用 `project_record_acceptance` 原有的任务、Run 和动作序号提交 `owner_decision`。填写 `snapshot`、`outcome`、`basis`、`disagreement`。对 `checks` 中的 `requirements`、`diff`、`verification`、`risk`、`independent_review`、`approvals` 逐一给出 `basis` 和 `status`（verified、open 或 defect）。
3. `complete` 要求全部 verified，提交交付清单 `items`、本次提交中的报告路径 `report`、报告内依次出现的命令与结果原行 `command`、`result`。登记生效后再用 `project_complete_task`，仍执行原审批与完成门。其余三种决定传空清单。缺证用 `supplement`，实质不符用 `repair`，实际派发另经 `project_request_repair`。策略未明用 `block`，在依据中列待确认项。更新决定前重新核读。
4. 用 `project_inspect` 的 review 与 acceptance 对照工作台详情。按 `project_effect` 的 action_id、operator、decided_by 和摘要关联原审批快照，核对版本、证据与分歧。原复核状态独立保留。列表中的 owner_complete 表示最近裁决，实际是否可完成以详情预检及执行重验为准。

#309 的常规文档路径保留。新增例外仅适用于可完整核读、已提交且干净的同一 Git 工作区。需要当前提交、Run、输入完全匹配，复核历史只有明确超时或识别出的格式故障且无具体发现。涉及高风险、明确要求独立复核或范围不明时，仍需独立复核。已配置 JUnit 的节点还会核对报告。原有负责人授权和逐次审批规则继续生效。

**待确认范围**包括下述条件以外的多工作树交付、未分类文件、删除变更、二进制、敏感或被遮盖的证据，以及补丁与变更文档合计超过 2 MiB 的交付。上述情况不使用工具故障例外。风险识别沿用原要求规则并补充对工作流、文件类型和差异的检查，未识别出的业务风险仍须负责人逐项核实。命令和结果原行可追溯到报告，测试是否覆盖原需求由独立复核者核读。

## 定向返修 · 同一 Run 补证后解除历史节点路径阻塞

返修起点 `c32a1d76206fea48eb1afadac64b556b9c45c2dd` 已含首次交付 `10b7dfcd302a6dc1114b4b6027238b9d3dd6145e`。独立复核时用下列范围查看返修。上文从 fe08a612 起的差异包含首次交付。

```bash
git diff c32a1d76206fea48eb1afadac64b556b9c45c2dd..HEAD
go test ./server/internal/kanban -count=1 -v -run '^TestProjectOwnerDecisionMergedNode$'
go test ./server/internal/kanban -count=1 -v -run '^TestProjectOwnerDecisionMergedNode'
go test -race -p 2 ./server/internal/kanban -count=1 -run '^TestProjectOwnerDecision(ConcurrentLateReceipt|MergedNode)$' -v
```

在隔离仓库中，`project_closeout_test.go` 的 `ownerMergedFixture` 生成真实的双亲合并提交、节点输出和已关闭的登记记录。补证后追加报告并通过 `project_review` 提交复核申请。审批后模拟复核器逐一调用读取工具，覆盖代码、报告和说明。两个样本使用相同的收尾工具和审批生命周期。

**修复前**只加对照测试，在 kanban 包目录执行 `go test . -count=1 -v -run '^TestProjectOwnerDecisionMergedNode$'`，退出码 1。无历史裁决的样本通过。已有 supplement 的样本即使当前版本通过独立复核，重新核读后显式登记 complete 仍被拒绝。

```text
--- PASS: TestProjectOwnerDecisionMergedNode/supplement=false
--- FAIL: TestProjectOwnerDecisionMergedNode/supplement=true
project closeout: unresolved owner evidence: separate_node_workspace
```

**判据**位于 `project_closeout_owner_evidence.go` 的 `readOwnerEvidence`、`closedNodeMerge` 和 `deliveryMerge`。仅在以下证据同时成立时，才把已关闭节点视为当前任务树中的历史交付。

- 当前 Run 的成功节点与任务登记表中的节点 ID、树 ID、分支、路径、closed 状态及合并回执一致。Git 不再登记该路径或检出该来源分支。
- 任务树检出 Run 的集成分支。登记的提交可唯一解析，位于本次交付的第一父链，具有两个父提交和系统的合并标题。若来源分支还在，必须仍指向第二父提交。
- 最新独立复核通过，绑定当前任务、Run、版本、图、工作区和提交。核读范围覆盖所有变更文件。完整合并 SHA 和节点归属参与快照，登记和完成时再次检查，原严格验收与权限门继续生效。

**修复后**对照两组均通过。迟到的通过回执单独到达时，详情仍显示 owner_supplement，直接完成被拒。负责人重新核读、显式替换并分别通过登记及完成审批后，任务才成功。原超时与新通过回执都保留。12 个反例验证活动中、未关闭、节点或路径或分支不符、缺少合并提交、集成目标不符、漏读文件、旧提交、工具超时、来源分支新增未合入提交和审批后登记变化均保持阻塞。

不为多树交付开放工具故障例外。无法核实来源的快进、压缩合并或自定义合并标题仍保留阻塞，需另行确认可采用的归属证据。测试未使用真实项目卡或外部复核会话，未模拟生产环境拆除目录的过程。

### 本次返修实测

命令沿用上文。扩展 Go 回归附加 `-json`，按带 Test 字段的 pass 事件计数，包含子测试。表中各组有重叠。

| 命令或范围 | 退出码 | 实测 |
| --- | ---: | --- |
| 修复前 MergedNode 对照 | 1 | 1 个子测试通过，1 个失败 |
| 修复后 MergedNode 和 MergedNodeGuards | 0 | 2 个顶层、14 个子测试通过 |
| 扩展 kanban 回归 | 0 | 69 个顶层，合计 244 项通过，含分级 49 项、裁决 61 项，0 跳过 |
| 上述 -race 命令 | 0 | 2 个顶层、4 个子测试通过，104.551 秒 |
| API TestProjectCloseoutToolWhitelist | 0 | 1 项通过 |
| web 目录运行 `npm ci --offline --ignore-scripts --no-audit --no-fund` 后执行上文 Vitest 命令 | 0 | 4 个文件共 66 项通过 |
| web 目录运行 `npm run typecheck` | 0 | TypeScript 检查通过 |

未跑全仓套件和线上端到端验证。模拟复核回执只用于验证收尾逻辑，本次提交仍需独立复核。
