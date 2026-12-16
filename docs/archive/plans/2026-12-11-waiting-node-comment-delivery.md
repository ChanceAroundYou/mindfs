# 等待节点留言投递：显式目标与幂等收口

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-YE（claimed 2026-12-11T00:57Z）

进行中。2026-12-11。

## 现象

工作流停在 `waiting_user` 的 Agent 节点时，用户留言走的是 Router 的显式
`router_answer_waiting_node`；但 `TaskStore.PostComment` 的显式目标入口只接受
「正在运行」的 Agent 节点。调用方明确把留言指向那个等待中的 NodeRun 时，得到
`ErrCommentTargetNotActive`，留言无法作为答复投入节点，也没有可用的显式重试入口。

## 契约

投递到等待节点是**显式动作**，不是隐式自动投递：

- `PostComment(ExpectedNodeRunID=<waiting_user Agent NodeRun>)` 在事务内解析目标；
  只有 Run 投影仍是 `waiting_user`、且是该节点最新尝试的 Agent 节点才接受。
- `Service.PostComment` 用留言正文与 `CommentID` 调用
  `AnswerWaitingWorkflowNode`，把节点的下一尝试作为答复重开（`user_answer` /
  `user_answer_activity_id`）。
- 成功把 `continue_requests` / `outbox_items` 置为 `consumed`；失败置为 `needs_user`
  并返回错误，留言可安全重试。
- `CommentID` 幂等：重复提交同一条留言不会开第二个尝试。
- HumanGate/非 Agent/历史等待行保持不可投递（审批走各自的显式入口）。

## 测试

- `server/internal/kanban/workflow_comments_waiting_delivery_test.go`
  - `TestPostCommentDeliversToExplicitWaitingNode`：等待节点收到显式留言 → 尝试 2
    携带答复、持久状态 consumed、重复提交不重复建尝试。
  - `TestPostCommentRejectsUnknownExplicitTarget`：未知目标仍回滚为
    `ErrCommentTargetNotActive`。

## 边界

不 push、不部署、不重启任何服务；不改 Router 的自动决策与 steer 语义。