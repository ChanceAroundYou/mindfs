# 答复停住节点：目标解析与幂等收口

> Scope IDs: G-WF（claimed 2026-12-06T08:52Z）

进行中。2026-12-06。

## 现象

kanban #152（`task_70b63385ab1806ab` / `run-fa2cd15a62cdea74`）的 `execute` 节点两次
blocked，停在 waiting_user。用户两次在任务里给出新指令，Router 都产出了
`answer_waiting_node` 决策并记录 `applied`，会话里还出现了「已把你的答复交给「execute」
节点，正在带着答复重跑。」的回执，但节点没有第三次尝试、没有新回合、没有任何执行。

数据库证据：

- `workflow_node_runs`：`…:execute::0:1` 与 `…:execute::0:2` 都永久停在 waiting_user，
  attempt 2 的 `input_json.user_answer_activity_id = act_97baec6e5b141d8e`，没有 attempt 3。
- `router_decisions`：`rdec_38981f52f1280b40`（2026-12-05T07:05:59Z）与
  `rdec_3b18f21f9ee1945d`（2026-12-06T05:32:26Z）的 `answer_waiting_node` 都把
  `node_run_id` 钉在陈旧行 `…:execute::0:1`，且 `status=applied`。

同一形态在 `task_45be4eeb3c90c809`（`verification-record::0:1/0:2`）复现，不是孤例。

## 根因

1. **工具挑最旧行**：`router_tools_answer.go::resolveAnswerTarget` 把每条历史
   waiting_user 行都当候选（Run 投影仍是 waiting_user，历史行也通过可答复判定），
   给定 `node_id` 时按 `ListWorkflowNodeRuns` 的升序取第一条 → 永远绑定 attempt 1。
2. **幂等快捷键吞掉新答复**：`workflow_node_answer.go` 只要存在
   `PrevAttemptID == nodeRunID` 的后继行就直接返回它（`1b9aebed` 为 apply 重放加的）。
   工具每次都递陈旧 ID，于是每条**新**答复都命中「已有后继 = 重放」分支：不建新尝试、
   不唤醒、不报错。
3. **回执说谎**：`activity_route_deliver.go::applyRouteAnswerWaiting` 无条件写
   「正在带着答复重跑」，决策也记为 `applied`。
4. **同类目标解析也有歧义**：不给 `node_id` 时 `answerTargetNodeRun` 会把同一节点的
   多个历史等待行当成多个候选（报「2 agent nodes are waiting (build、build)」）。

## 修复

- `resolveAnswerTarget`：候选按 (node_id, loop_path, iteration) 折叠到**最新 attempt**；
  `node_id` 匹配后仍返回该节点的最新尝试。
- `answerTargetNodeRun`：同样折叠到每个节点的最新尝试；显式 ID 不在 waiting 行里但该
  节点投影仍是 waiting_user 时，向前解析到当前最新可答复尝试（陈旧 ID 兼容），投影
  已离开 waiting_user 才明确失败。
- `AnswerWaitingWorkflowNode`：
  - 幂等判据改为 **`input["user_answer_activity_id"] == activityID`**：同一答复活动重放
    返回既有尝试；不同活动一律建 attempt+1。
  - 新尝试永远从**当前最新**尝试派生（`PrevAttemptID` 指向它）。
  - 返回值新增 `created` 事实供回执使用。
- `applyRouteAnswerWaiting`：只有 `created=true` 才写「正在带着答复重跑」；重放时写
  「这条答复此前已交给「X」节点，重跑已在进行，无需重复提交。」

## 测试（先红后绿）

- `workflow_node_answer_test.go`
  - 连续两次答复（不同 activity）→ attempt 2、attempt 3，第三次回合同会话带答复。
  - 第二次答复仍用 attempt 1 的陈旧 ID → 仍建 attempt 3（不再被当成重放）。
  - 同一 activity 重放 → 不建新行、不跑新回合（保留既有幂等用例）。
  - 首次答复后不给 ID 再答一次 → 不再误报多候选。
- `router_tools_answer_test.go`
  - 同一节点两行 waiting_user 时，`node_id="build"` 绑定 attempt 2 而非 attempt 1；
    不给 `node_id` 也只绑定 attempt 2。
- `activity_route_answer_test.go`
  - `created=false` 时回执不得声称「正在带着答复重跑」。

## 非目标

- 不改节点执行/唤醒生命周期，不新增执行路径。
- 不改 `retry_node` 的幂等语义（它按 `retry` 语义只应该建一次）。
- 不清理历史 waiting_user 行（它们是只读证据）。
