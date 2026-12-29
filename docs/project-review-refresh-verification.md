# #319 独审回执缺少返修来源的隔离验证

基线 `c77d79899d615c93992b714c579c8af1f9fce027`，分支 `task-319`。在仓库根执行只读查询，两次均返回同一权限错误。

```console
$ mindfs task get '#314' --json
error: actionclass: effective mandate missing; action_status=fail_closed; code=mandate_missing
$ mindfs task get '#318' --json
error: actionclass: effective mandate missing; action_status=fail_closed; code=mandate_missing
```

两张卡的原回执不可见。测试只模拟题述两种状态和缺少 `repair_source` 的现象，不认定卡号与具体状态的对应关系。样例内容、复核模型输出、审批人和任务数据均来自夹具。测试使用临时 Git 仓库、隔离 SQLite、实际文件读取工具和服务端审批、复核、重排逻辑。工作流唤醒由夹具接住。未验证线上历史原因、真实模型输出、跨进程同时启动或实际部署，未运行全仓测试。

## 根因与修复前反例

旧回执将 findings 和 missing 合并，部分只另存 verdict，无法还原缺陷或纯缺证。查询在校验失败时省略来源，负责人看不到原因。相同快照的通过结论会被直接复用，即使负责人已要求返修。失败结论则可反复新建复核。原启动写入只按 action ID 去重，不同请求能同时通过。首次无来源返修还有单独的兼容路径。

以下命令均在 `server/internal/kanban` 执行。首轮只加入复现用例，后续扩充断言，日志行号对应当时的测试文件。摘录保留命令和输出原行。

```console
$ go test . -run '^TestProjectReviewRefresh' -count=1
--- FAIL: TestProjectReviewRefreshOwner (0.44s)
    project_review_refresh_test.go:43: want legacy_unstructured and next step, got reason=<nil> next=<nil> source=<nil>
    project_review_refresh_test.go:51: owner repair blocked by {"action_id":"review-a","next":"沿用原回执，直接尝试 project_complete_task。","reason":"","run_id":"run-closeout","started":false,"state":"review_reused","status":"passed","task_id":"task-task-a"}
--- FAIL: TestProjectReviewRefreshOnce (0.31s)
    project_review_refresh_test.go:65: want legacy_unstructured and next step, got reason=<nil> next=<nil> source=<nil>
    project_review_refresh_test.go:113: review calls=4 want 1
    project_review_refresh_test.go:115: want mixed_evidence and next step, got reason=<nil> next=<nil> source=<nil>
    project_review_refresh_test.go:117: same version can loop: ""
    project_review_refresh_test.go:120: late duplicate: <nil>
FAIL
FAIL	mindfs/server/internal/kanban	0.949s
FAIL
```

扩展测试先发现无来源首派仍能通过，随后把正向用例推进到审批后实际重排，发现执行代次变化掩盖了已消费状态。

```console
$ go test . -run '^TestProjectReviewRefresh' -count=1
--- FAIL: TestProjectReviewRefreshOnce (0.37s)
    project_review_refresh_test.go:184: mixed findings authorized a source-free repair
FAIL
FAIL	mindfs/server/internal/kanban	1.475s
FAIL
$ go test . -run '^TestProjectReviewRefreshOwner$' -count=1
--- FAIL: TestProjectReviewRefreshOwner (0.85s)
    project_review_refresh_test.go:105: want consumed and next step, got reason=stale_version next=核对当前 Run、要求和交付版本，按当前范围提交 project_review。 source=<nil>
FAIL
FAIL	mindfs/server/internal/kanban	1.054s
FAIL
```

## 负责人可见的结果

`project_inspect(view=review)` 保留原 recovery。无法派发时，`repair_blocked_reason` 和 `repair_next` 给出判断及动作。独审读取结果与结构化来源分开存储，诊断字段无授权作用。

| 情况 | 结果及下一步 |
| --- | --- |
| 旧否决仅有文本或 verdict，或旧通过与 owner_repair 冲突 | `legacy_unstructured`。核准完整交付和依赖范围，按当前版本申请一次 project_review。历史原文不产生来源。 |
| 混合发现与缺证、仅有缺陷描述、重新取证输出无效 | 分别返回 `mixed_evidence`、`no_verified_defect`、`refresh_failed`。核对缺项或执行错误。同条件显式 retry_of 仍须原复核者和用户确认。 |
| 版本或节点代次变化 | `stale_version`。旧来源失效，允许对新快照复核。相同快照并发四个不同 action 只执行一次，完成后普通请求复用回执。 |
| 明确缺陷 | 只读独审逐文件核对要求原文与完整文件行。新 `review_defect` 经审批和事务复校后原节点代次只增一，生成一条事实。已消费显示 `consumed`，查看既有结果。跨来源重复和变更后的旧预检均被拒绝。 |
| 纯缺证 | 仅 `review_missing` 定向补证。沿用补证去重及缺陷预算隔离。 |

新写入的 verdict JSON 保留证据格式版本及混合状态。重新取证标记与新复核行同事务落库，启动时复查前序回执及在途状态。无来源派发在预检与写事务中共用拦截。无数据库结构迁移，旧读取器可忽略新增 JSON 字段。回退代码会失去新增防重与诊断，保留历史回执。

## 修复后原始输出节选

下列回归共 117 个顶层测试通过。首次扩大回归中，TestProjectReviewOutput 暴露了将 pass 同时声明缺口的解析错误误判为旧否决的问题。修正后按有效否决区分，保留超时、输出异常及未知结果原有的恢复路径。

```console
$ go test . -run '^Test(LCProjectCloseout|Project(Closeout|Routine|Owner|Acceptance|Review|Approval|DeliveryReview|Repair|PureEvidence|DualRepair)|RouterToolSurfaceMatchesGolden)' -count=1 -v
--- PASS: TestProjectReviewReissueAfterUnknownOrFailure (0.85s)
--- PASS: TestProjectOwnerDecisionOutcomes (3.74s)
--- PASS: TestProjectReviewOutput (1.20s)
--- PASS: TestProjectRepairCrossSourceLineAnchor (0.00s)
--- PASS: TestProjectRepairCrossSourceHistoricalReviewThenFailure (0.06s)
--- PASS: TestProjectRepairCrossSourceHistoricalFailureGeneration (0.04s)
--- PASS: TestProjectReviewMissingRealDeliveryAndAvailability (0.30s)
--- PASS: TestProjectRepairTransactionRejectsStalePreflight (0.26s)
--- PASS: TestProjectReviewDefectRealReviewAndFence (0.58s)
--- PASS: TestProjectReviewFenceRejectsStaleWriters (0.10s)
--- PASS: TestProjectReviewFenceChecksFactsBeyondTimestamp (0.54s)
--- PASS: TestProjectReviewInterruptedBeforeLaunch (0.80s)
--- PASS: TestProjectReviewSharedDatabase (0.32s)
--- PASS: TestProjectReviewRefreshOwner (1.02s)
--- PASS: TestProjectReviewRefreshOnce (0.44s)
--- PASS: TestProjectReviewRefreshNoDefect (0.89s)
    --- PASS: TestProjectReviewRefreshNoDefect/malformed (0.32s)
    --- PASS: TestProjectReviewRefreshNoDefect/free_text (0.28s)
    --- PASS: TestProjectReviewRefreshNoDefect/pure_missing (0.29s)
--- PASS: TestProjectReviewScopeAndReuse (4.87s)
--- PASS: TestProjectReviewReceiptStopsRepeatedWork (0.10s)
--- PASS: TestRouterToolSurfaceMatchesGolden (0.00s)
PASS
ok  	mindfs/server/internal/kanban	87.468s
```

竞态检测重复三轮。每轮并发断言要求四个不同 action 只能调用一次独审，迟到请求不能启动第二次。负责人用例覆盖同一审批重放和一次原节点重排。

```console
$ go test -race . -run '^TestProjectReviewRefresh' -count=3 -v
--- PASS: TestProjectReviewRefreshOwner (7.69s)
--- PASS: TestProjectReviewRefreshOnce (2.23s)
--- PASS: TestProjectReviewRefreshNoDefect (4.11s)
--- PASS: TestProjectReviewRefreshOwner (7.91s)
--- PASS: TestProjectReviewRefreshOnce (2.11s)
--- PASS: TestProjectReviewRefreshNoDefect (5.03s)
--- PASS: TestProjectReviewRefreshOwner (7.70s)
--- PASS: TestProjectReviewRefreshOnce (2.29s)
--- PASS: TestProjectReviewRefreshNoDefect (4.20s)
PASS
ok  	mindfs/server/internal/kanban	45.262s
```

## #319 首次返修 · 本卡拆分目标

首版 `5225658f163d9930ec21c50375114d9dc9ab25bd`，本次验证的代码版本为 `510ccd1378dd02e91e35729870e43ecb619a3f0c`。下列测试继续使用隔离库。#314、#318 的只读权限限制仍在，未重新访问或改动真实卡片。

### 反例与结果

模拟两张卡共用同一条拆分消息。当前卡原始输入只有“动手修复吧”，最近留言是“请继续”，只有本卡目标写明“将 Label 的返回值设为 red”。只读独审通过工具实际读取 `main.go`，文件原行是 `func Label() string { return "blue" }`。

首版提示包含本卡目标，校验却只在原始输入与最近留言拼接后的字符串中查找，导致合法引用丢失、跨字段引用通过。缺陷校验只排除了 `evidence_missing`，普通 `missing` 非空时也能产生来源。

| 隔离用例 | 本次结果 |
| --- | --- |
| 只引用本卡拆分目标 | 审批后执行只读独审，返回新 action 的 `review_defect`。无来源请求被拒。返修审批前节点未变，批准及重放后同一节点只推进一代，写入一条事实，查询显示 `consumed`。 |
| 另一张卡的目标、三种跨字段拼接、仅在 findings 内放入缺陷 JSON | 返回 `no_verified_defect`，缺陷表没有写入。原始要求、本卡目标和最近留言仍各自支持字段内逐字引用。 |
| 缺陷与 missing 或 evidence_missing 并存 | 返回 `mixed_evidence`，不发布返修或补证来源。 |
| 事务内模拟历史跨字段引用、已标混合的旧缺陷、目标追加约束 | 三者均被拒绝。目标追加约束后原引用仍存在，完整输入摘要能识别版本变化。每次模拟均回滚。 |

实现沿用消息摘要和文件行去重规则。拆分目标及其身份由原有 `baseline.Inputs` 绑定。历史回执若只保留合并文本，无法从中恢复混合缺证的原始字段。

### 命令与结果原行节选

在 `server/internal/kanban` 执行。首版加入复现用例后，以下三项失败。行号对应复现时的测试文件。

```console
$ go test . -run '^TestProjectReviewSplitDefect$' -count=1 -v
    project_review_split_defect_test.go:93: goal-only requirement lost source: no_verified_defect
    project_review_split_defect_test.go:84: want no_verified_defect and next step, got reason=<nil> next=<nil> source={review_defect pact-37aa98d1148d11878bd95a6a85edb595 0}
    project_review_split_defect_test.go:88: invalid defect persisted
    project_review_split_defect_test.go:84: want mixed_evidence and next step, got reason=<nil> next=<nil> source={review_defect pact-1e16841b4f4cbde20d9d4c44002d28d4 0}
    project_review_split_defect_test.go:88: invalid defect persisted
--- FAIL: TestProjectReviewSplitDefect (3.50s)
    --- FAIL: TestProjectReviewSplitDefect/goal_only (0.44s)
    --- FAIL: TestProjectReviewSplitDefect/input_latest (0.40s)
    --- FAIL: TestProjectReviewSplitDefect/missing_on_input (0.38s)
FAIL
FAIL	mindfs/server/internal/kanban	3.808s
FAIL
```

返修后共 118 个顶层测试通过。竞态检测重复三轮，每轮覆盖拆分目标和旧回执取证。

```console
$ go test . -run '^Test(LCProjectCloseout|Project(Closeout|Routine|Owner|Acceptance|Review|Approval|DeliveryReview|Repair|PureEvidence|DualRepair)|RouterToolSurfaceMatchesGolden)' -count=1 -v
--- PASS: TestProjectRepairCrossSourceLineAnchor (0.00s)
--- PASS: TestProjectRepairCrossSourceHistoricalReviewThenFailure (0.05s)
--- PASS: TestProjectRepairCrossSourceHistoricalFailureGeneration (0.03s)
--- PASS: TestProjectReviewMissingRealDeliveryAndAvailability (0.33s)
--- PASS: TestProjectRepairTransactionRejectsStalePreflight (0.27s)
--- PASS: TestProjectReviewDefectRealReviewAndFence (0.61s)
--- PASS: TestProjectReviewRefreshOwner (0.97s)
--- PASS: TestProjectReviewRefreshOnce (0.33s)
--- PASS: TestProjectReviewRefreshNoDefect (0.78s)
--- PASS: TestProjectReviewScopeAndReuse (4.44s)
--- PASS: TestProjectReviewSplitDefect (3.68s)
    --- PASS: TestProjectReviewSplitDefect/goal_only (0.60s)
        --- PASS: TestProjectReviewSplitDefect/goal_only/legacy_joined (0.00s)
        --- PASS: TestProjectReviewSplitDefect/goal_only/legacy_mixed (0.00s)
        --- PASS: TestProjectReviewSplitDefect/goal_only/changed_goal (0.00s)
    --- PASS: TestProjectReviewSplitDefect/other_card (0.38s)
    --- PASS: TestProjectReviewSplitDefect/input_latest (0.38s)
    --- PASS: TestProjectReviewSplitDefect/input_goal (0.38s)
    --- PASS: TestProjectReviewSplitDefect/goal_latest (0.39s)
    --- PASS: TestProjectReviewSplitDefect/free_text (0.39s)
    --- PASS: TestProjectReviewSplitDefect/missing (0.39s)
    --- PASS: TestProjectReviewSplitDefect/evidence_missing (0.39s)
    --- PASS: TestProjectReviewSplitDefect/missing_on_input (0.39s)
PASS
ok  	mindfs/server/internal/kanban	90.780s
$ go test -race . -run '^TestProjectReview(Refresh|SplitDefect)' -count=3 -v
--- PASS: TestProjectReviewRefreshOwner (7.98s)
--- PASS: TestProjectReviewRefreshOnce (2.17s)
--- PASS: TestProjectReviewRefreshNoDefect (4.08s)
--- PASS: TestProjectReviewSplitDefect (25.24s)
--- PASS: TestProjectReviewRefreshOwner (7.83s)
--- PASS: TestProjectReviewRefreshOnce (2.09s)
--- PASS: TestProjectReviewRefreshNoDefect (4.03s)
--- PASS: TestProjectReviewSplitDefect (22.89s)
--- PASS: TestProjectReviewRefreshOwner (7.04s)
--- PASS: TestProjectReviewRefreshOnce (1.90s)
--- PASS: TestProjectReviewRefreshNoDefect (3.66s)
--- PASS: TestProjectReviewSplitDefect (22.95s)
PASS
ok  	mindfs/server/internal/kanban	113.978s
```

### #319 累计交付清单

在仓库根目录执行，包含首版和本次返修。

```console
$ git diff --name-only c77d79899d615c93992b714c579c8af1f9fce027 510ccd1378dd02e91e35729870e43ecb619a3f0c
docs/project-review-refresh-verification.md
docs/upstream-customizations.yaml
server/internal/kanban/project_delivery_review.go
server/internal/kanban/project_extra.go
server/internal/kanban/project_repair_fact.go
server/internal/kanban/project_repair_inputs.go
server/internal/kanban/project_repair_source.go
server/internal/kanban/project_review_defect.go
server/internal/kanban/project_review_defect_test.go
server/internal/kanban/project_review_interruption_test.go
server/internal/kanban/project_review_refresh.go
server/internal/kanban/project_review_refresh_test.go
server/internal/kanban/project_review_scope.go
server/internal/kanban/project_review_split_defect_test.go
server/internal/kanban/project_usage.go
```

## #319 补证 · 负责人只读核对与隔离用例对照

### 历史样例的来源与边界

以下内容来自负责人通过 `project_inspect(view=review)` 只读核对后的转述。两张卡均为 `status=failed`，`completion_gap` 和 `recovery.state` 均为 `owner_repair`，返回中均无 `repair_source`。执行端的直接读取受开头所列 `mandate_missing` 限制，本次未再次访问真实卡片。

| 卡片及核对时间（UTC） | Run、复核 action 与提交 | 负责人转述的 findings 摘要 |
| --- | --- | --- |
| #314 · 2026-12-29T14:25:15Z | `run-8a2080b352304bf9` · `pact-8661ddea44bbb1ec8c733ff9514a583b` · `420cf8ec` | 对 ownerAcceptance 的适用范围概括过宽，未确认工作树清洁。 |
| #318 · 2026-12-29T14:25:19Z | `run-35bc80074749b5c1` · `pact-129c4c07bb32d8eab3b925dff382a809` · `cf8e8708` | 第 6 节自匹配，Bash 数组只遍历首项，跨树原件不可读。 |

**#314 对照。** `TestProjectReviewRefreshOwner` 模拟负责人判返修且缺少来源。修复前旧通过回执会提示直接完成，查询缺少阻塞原因和下一步。修复后提示 `legacy_unstructured`，允许一次当前版本独审。夹具中只有新核实的结构化缺陷经审批后才能重排，消费后显示 `consumed`。该夹具以旧通过结论起步，与 #314 的失败状态不同。`TestProjectReviewRefreshNoDefect/free_text` 另行验证文字描述无法产生来源。未核验 #314 所述范围与清洁状态。

**#318 对照。** `TestProjectReviewRefreshOnce` 模拟旧否决无来源。修复前四个并发请求执行四次独审，结束后仍能启动。修复后只执行一次，同版本重复请求复用回执，版本变化后旧来源失效。新输出同时列出发现与缺证时显示 `mixed_evidence`。`TestProjectReviewSplitDefect/missing_on_input` 在首版曾错误发布来源，本次复跑确认拦截。只有纯缺证用例返回定向补证的 `review_missing`。该失败夹具的恢复状态为 `review_not_passed`，#318 的 `owner_repair` 由上面的负责人用例单独覆盖。未重演 #318 的脚本或跨树读取。

两组用例分别覆盖状态和校验分支，没有逐字回放真实回执。混合文字无法证明原始结构化字段、来源消费情况或版本有效性，不能据此派发返修或补证。上述结果仅反映隔离验证，线上恢复情况未知。

### 补证前版本、清洁状态与累计交付

负责人转述的 `router_git_inspect` 结果为 `task-319`、`HEAD=e16c01e3db0b47aa463b1461148e9ac223fcf2fe`、`files=[] total=0`。本地在仓库根核对如下。工作树清洁，该版本相对父提交仅增加 108 行报告。相对任务基线累计变更 15 个文件。

```console
$ git status --short --branch
## task-319
$ git rev-parse HEAD
e16c01e3db0b47aa463b1461148e9ac223fcf2fe
$ git rev-parse HEAD^
510ccd1378dd02e91e35729870e43ecb619a3f0c
$ git show --format= --numstat HEAD
108	0	docs/project-review-refresh-verification.md
$ git diff --name-only c77d79899d615c93992b714c579c8af1f9fce027 HEAD
docs/project-review-refresh-verification.md
docs/upstream-customizations.yaml
server/internal/kanban/project_delivery_review.go
server/internal/kanban/project_extra.go
server/internal/kanban/project_repair_fact.go
server/internal/kanban/project_repair_inputs.go
server/internal/kanban/project_repair_source.go
server/internal/kanban/project_review_defect.go
server/internal/kanban/project_review_defect_test.go
server/internal/kanban/project_review_interruption_test.go
server/internal/kanban/project_review_refresh.go
server/internal/kanban/project_review_refresh_test.go
server/internal/kanban/project_review_scope.go
server/internal/kanban/project_review_split_defect_test.go
server/internal/kanban/project_usage.go
```

### 本次正反向复跑

在上述干净版本的 `server/internal/kanban` 执行，以下摘录结果原行。四个顶层用例均通过。

```console
$ go test . -run '^TestProjectReview(RefreshOwner|RefreshOnce|RefreshNoDefect|SplitDefect)$' -count=1 -v
--- PASS: TestProjectReviewRefreshOwner (0.85s)
--- PASS: TestProjectReviewRefreshOnce (0.31s)
--- PASS: TestProjectReviewRefreshNoDefect (0.71s)
    --- PASS: TestProjectReviewRefreshNoDefect/malformed (0.22s)
    --- PASS: TestProjectReviewRefreshNoDefect/free_text (0.25s)
    --- PASS: TestProjectReviewRefreshNoDefect/pure_missing (0.24s)
--- PASS: TestProjectReviewSplitDefect (3.62s)
    --- PASS: TestProjectReviewSplitDefect/goal_only (0.53s)
        --- PASS: TestProjectReviewSplitDefect/goal_only/legacy_joined (0.00s)
        --- PASS: TestProjectReviewSplitDefect/goal_only/legacy_mixed (0.00s)
        --- PASS: TestProjectReviewSplitDefect/goal_only/changed_goal (0.00s)
    --- PASS: TestProjectReviewSplitDefect/other_card (0.35s)
    --- PASS: TestProjectReviewSplitDefect/input_latest (0.38s)
    --- PASS: TestProjectReviewSplitDefect/input_goal (0.37s)
    --- PASS: TestProjectReviewSplitDefect/goal_latest (0.44s)
    --- PASS: TestProjectReviewSplitDefect/free_text (0.41s)
    --- PASS: TestProjectReviewSplitDefect/missing (0.36s)
    --- PASS: TestProjectReviewSplitDefect/evidence_missing (0.35s)
    --- PASS: TestProjectReviewSplitDefect/missing_on_input (0.42s)
PASS
ok  	mindfs/server/internal/kanban	5.714s
```

已有的 118 个顶层测试回归和三轮竞态检测见「#319 首次返修 · 本卡拆分目标」下的「命令与结果原行节选」，对应代码版本 `510ccd1378dd02e91e35729870e43ecb619a3f0c`。本次仅复跑上列隔离用例。
