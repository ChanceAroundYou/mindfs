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
