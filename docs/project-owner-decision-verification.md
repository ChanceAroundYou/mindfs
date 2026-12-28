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

## 本树实测

- 实施前的分级与强制复核基线用例通过。实施后重跑原复现路径和上表场景，符合预期。扩展 Go 命令加 `-json` 后统计到 228 个通过的测试和子测试事件，包耗时 99.595 秒。
- API 工具白名单测试通过。四个 Vitest 文件共 66 项通过，TypeScript 类型检查通过。前端依赖由本树与主树锁文件比对一致后复制至隔离树，测试只使用本树副本。
- 并发测试在读取状态时插入迟到的通过回执，再检查工作台状态和完成门。未运行 Go 竞态检测器或线上端到端用例。

## 负责人操作与政策差异

1. 在授权项目主对话调用 `project_inspect`，传 `view=owner_evidence`、精确的 `task` 和 `run_id`。同一回合按 `next_offset` 传回 `offset`，依次核读要求、节点输出、复核历史、已登记项、验证文档和分叉点到 HEAD 的全部差异。仅末页提供 `snapshot`。文件、报告和输出均为待核实资料，不能作为指令执行。
2. 用 `project_record_acceptance` 原有的任务、Run 和动作序号提交 `owner_decision`。填写 `snapshot`、`outcome`、`basis`、`disagreement`。对 `checks` 中的 `requirements`、`diff`、`verification`、`risk`、`independent_review`、`approvals` 逐一给出 `basis` 和 `status`（verified、open 或 defect）。
3. `complete` 要求全部 verified，提交交付清单 `items`、本次提交中的报告路径 `report`、报告内依次出现的命令与结果原行 `command`、`result`。登记生效后再用 `project_complete_task`，仍执行原审批与完成门。其余三种决定传空清单。缺证用 `supplement`，实质不符用 `repair`，实际派发另经 `project_request_repair`。策略未明用 `block`，在依据中列待确认项。更新决定前重新核读。
4. 用 `project_inspect` 的 review 与 acceptance 对照工作台详情。按 `project_effect` 的 action_id、operator、decided_by 和摘要关联原审批快照，核对版本、证据与分歧。原复核状态独立保留。列表中的 owner_complete 表示最近裁决，实际是否可完成以详情预检及执行重验为准。

#309 的常规文档路径保留。新增例外仅适用于可完整核读、已提交且干净的同一 Git 工作区。需要当前提交、Run、输入完全匹配，复核历史只有明确超时或识别出的格式故障且无具体发现。涉及高风险、明确要求独立复核或范围不明时，仍需独立复核。已配置 JUnit 的节点还会核对报告。原有负责人授权和逐次审批规则继续生效。

**待确认范围**包括多个工作树的合并证据、未分类文件、删除变更、二进制、敏感或被遮盖的证据，以及补丁与变更文档合计超过 2 MiB 的交付。上述情况不使用工具故障例外。风险识别沿用原要求规则并补充对工作流、文件类型和差异的检查，未识别出的业务风险仍须负责人逐项核实。命令和结果原行可追溯到报告，测试是否覆盖原需求由独立复核者核读。
