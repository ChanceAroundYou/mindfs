# 传送可靠性：agent loop 中途注入、显式未送达与水位兜底

> Scope IDs: G-WS（claimed 2026-12-07T17:11Z）

## 背景

用户反馈（2026-12-07）问题 3：「有时候会连续（时间上可能有间隔）丢出来太多话，或者总结不准丢信息。」
批次 4（D4）经核实对应三处传送可靠性缺口：

1. 留言绑定到运行中的节点后，真正投递发生在**节点收尾**（`reconcileWorkflowCommentsAfterNodeRun` 调
   `SendWorkflowComment`）。长节点跑了几十分钟，用户的补充消息只能在节点结束后作为一个新回合送达；
   `Pool.Steer` 端口已存在（receipts：confirmed/sent/rejected/unknown），但没有调用方。
2. `blockCommentRows`（无投递能力 / 任务已终态）把留言标成 `blocked`，**用户看不到任何未送达提示**。
3. `last_output_at` 写库只在帧到达时按 30s/20 帧节流；工具调用间隙没有帧，库内水位会长期落后于内存值。
   写库失败也只记日志，没有重试。

## 不变量

1. 一条留言最多投一次；`unknown` 回执**不得自动重放**（spec 2026-11-09）。
2. 不支持中途注入（rejected）时退回既有 FIFO：节点收尾投递，不丢留言、不跳队。
3. 未送达必须可见：写一条 needs_user 的 attention 行，说明原因与下一步。
4. 水位是诊断/证据，不是状态机；定时兜底只补写内存里比库新的值，失败不阻断回合。

## 改动

1. `turn_watermark.go`：新增 `FlushQuietSessionTurnWatermarks(ctx, now)`——把 `lastOutput > flushedAt` 且
   距上次 flush ≥30s 的条目补写一次；`service_watermark_flusher.go` 提供 30s ticker（`sync.Once`），
   `workspace_build.go` 与 `workspace.go` 装配处启动。
2. `workflow_comments.go`：`blockCommentRows` 增加原因参数，落一条去重的 needs_user attention 行
   （「留言未送达：…；请重发或重试节点」）。空正文阻塞仍静默（不是真实留言）。
3. 新增 `workflow_comments_steer.go`：`WorkflowCommentSteerInput` / `WorkflowCommentSteerReceipt` 与
   `ActivityCommentSteerer` 端口；`ActivityService.SetWorkflowCommentSteerer`，由 `Service` 在
   `ActivityServiceForRoot` 注入。
4. `activity_route_deliver.go`：绑定成功后尝试中途注入（10s 超时）——
   - `confirmed` → `steer_confirmed`；`sent` → `steer_sent`；两者离开 open 队列，节点收尾不重投。
   - `rejected` → 保持 `queued`（既有 FIFO）。
   - `unknown` / 传输错误 → `unknown` 状态 + needs_user attention「投递结果未知，不会自动重发」。
   注入失败绝不让 Router 决策失败。
5. api：`appcontext_workflow_steer.go` 实现端口（`GetAgentPool` → `SupportsSteer` → `Steer`），
   用节点行上的 agent 组 pool key；`workspace.go` / `workspace_build.go` 注入。

## 测试

- `FlushQuietSessionTurnWatermarks`：t0 flush、t0+10s 只进内存、t0+31s 兜底写库；未变化条目不重复写。
- `blockCommentRows`：无 sender 时出现 needs_user attention 行，状态仍是 blocked；同一留言重复 reconcile 不重复出卡。
- steer：confirmed/sent 写 `steer_sent|steer_confirmed`；rejected 保持 queued；unknown → `unknown` 状态 +
  attention 行；寄存器不被二次投递。
- api 端口：fake pool 不支持时返回 rejected（编译期接口断言）。

## 验收

`go test ./server/internal/kanban/ -count=1`、`go test ./server/... -count=1`、`go vet`、
`tsc --noEmit`、全量 vitest、`make check-upstream` 通过。

## 执行记录

（2026-12-08，branch `main` 工作区）

- 水位兜底：`FlushQuietSessionTurnWatermarks` + `service_watermark_flusher.go`（30s ticker、`sync.Once`），
  `workspace_build.go` 启动。`TestTurnWatermarkQuietFlushCatchesUpAfterToolGap` 覆盖
  「t0 首帧写库 → t0+10s 只进内存 → t0+31s 补写 → t0+62s 不重复写」。
- 未送达可见：`blockCommentRows` 增加 `runID` 与原因，落 `wf:comment:<id>:blocked` needs_user 卡片；
  两处调用（任务已结束 / 无投递通道）都带原因。`TestBlockedCommentsLeaveVisibleNotDeliveredNotice`
  钉住「重复 reconcile 只有一张卡」。
- 中途注入：`workflow_comments_steer.go` 端口 + `activity_route_deliver.go::trySteerComment`（10s 超时）；
  api 适配器 `appcontext_workflow_steer.go`。`TestDeliverSteersIntoRunningNode` /
  `TestDeliverFallsBackToFIFOWhenSteerRejected` / `TestDeliverMarksUnknownSteerAsNotAutoReplayed`
  钉住 confirmed、rejected、unknown 三种回执。unknown 行不进入 open 集合，永不自动重放。
- 装配范围：只接 `workspace_build.go`。`workspace.go::emptyWorkspace` 是 control 上陌生账户的空只读
  工作区（无 roots、无会话、不起任何 sweeper），留言与水位都不会经过它，因此不接端口。
- 当前没有适配器实现 `SteerCapability`（`agent/types` 的 default 为 false），所以线上路径恒为
  rejected → 既有 FIFO；端口与状态机已就绪并有 fake 测试，接入适配器后无需再改看板侧。
- 验证：`go build ./...` 通过；steer/block/watermark 定向测试通过。`go vet` 在
  `server/internal/api/http_feishu_relay_test.go:174` 报既有 lock-copy 告警（本次未触碰该文件）。

## 边界

不 push、不部署、不重启任何服务；不改 steer spec。