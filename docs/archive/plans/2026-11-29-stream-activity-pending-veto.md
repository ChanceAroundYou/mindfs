# 流活动否决：活事件还在到，轮询不得把 pending 判成完成

> Scope IDs: G-SQ（claimed 2026-11-29T02:34Z）

## 背景与取证

远端节点（pc / wsl）的会话在跑自主循环时，输入框上方的状态条仍会 5 秒左右跳一次。
2026-11-29 用 Playwright 直连线上（`root=wind-diff-world-model&session=1795874916-a3f999f9475b`）
抓到两条独立通道同时存在：

- WS 还在持续推**活事件**（`tool_call` / `tool_call_update`，时间戳是当下；
  pc 侧日志在跑 `ScheduleWakeup` / `ListAgents`）；
- pc 的 `/api/replying-sessions` 每 5s 返回的列表里**没有**这个会话。

服务端机制：回合边界之后到达的后台流事件会经 `BroadcastSessionStream` →
`AppendReplyEvent` 惰性重建 `SessionPendingState`，但新条目 `RootID=""`、`Active=false`；
`ListReplyingSessions` 恰好跳过这种形状（空 RootID 或 `!Active && !AwaitingAnswer`），
而 `ReplayPending` 仍会把它的 `ReplyingList` 重放给客户端。

于是客户端每 5s 做一次错误的完成判定：pending 表 true→false → 重锚 → ready →
重放 → 活事件再把灯点亮。G-SO 只拦住了「重放快照点亮 pending」，拦不住这条
「活事件点亮、轮询熄灭」的反向循环。

## 改动（B：前端止血）

- `web/src/shared/streamActivity.ts`（新）：模块级活动时钟，按 pending 键
  （`nodeId::rootId::sessionKey`）记录最近一次**活事件**时间；提供 note / 判定 / prune。
- `web/src/app/realtimeWsSessionStream.ts`：`markStreamPending` 在 `_replay` 早退之后
  调 `noteStreamActivity(ck)`。重放快照、`message_done`、`error` 都不刷新时钟。
- `web/src/shared/pendingCompletion.ts`：新增纯函数 `retainRecentlyActivePending`，
  把「上一轮 pending、本轮轮询缺席/为 false、但 TTL 内有活事件」的键保回 true；
  没有要保留的键时原样返回入参对象。
- `web/src/app/useReplyingSessionPoll.ts`：节点合并之后、完成差分（`newlyCompletedPendingKeys`
  / `completedPendingKeys`）之前套用活动否决，并先 `pruneStreamActivity(now)`。

### N 的取值

`STREAM_ACTIVITY_TTL_MS = 15_000`（3 个轮询周期）：

- 下界：必须大于轮询周期 + 一轮请求抖动，否则两个 5s 周期之间只要有一轮列表晚到，
  灯仍会灭一次。10s 只留一个周期余量，线上重放时长见过 5.3–5.5s，太薄。
- 上界：TTL 就是「流真的停了以后，完成音/未读/重锚最晚延迟多久」。15s 是用户
  可接受的收尾延迟；再往上（30s+）会话真结束后灯会长时间亮着。
- 10–15s 区间内取上沿，用可感知的 15s 延迟换「不再跳变」的确定性。

## 针对测试

| 测试 | 钉住什么 |
|---|---|
| `web/tests/stream-activity-veto.test.mjs` | TTL 边界（14999ms 活跃 / 15000ms 过期）、prune 只清过期键、活跃键在轮询缺席时保持点亮、静默键照常清除、不就地修改合并结果、活跃事件不能凭空点亮、`_replay` 与终止事件不刷新时钟、handler 记录的活动键与 pending 键同口径、轮询 hook 里 prune → retain → 差分 的顺序 |
| `web/tests/replay-snapshot-no-pending.test.mjs` | G-SO：reset 批帧才打 `_replay`，重放不置 pending（本次只补 `streamActivity` 桩） |

## 验证

- 目标测试 + 相关流/轮询测试全绿。
- 前端全量 Vitest：300 文件 / 1099 测试通过（6 skipped）。
- `npm run typecheck` 通过；`npm run build` 通过。
- 浏览器复验（用 worktree 构建产物替换线上资产）：活事件期间状态条保持点亮，
  轮询不再触发重锚（`replayMarker: True` 的验证脚本已具备）。

## 风险与兜底边界

- **僵尸流**：服务端如果永远不再发终止事件、而流也没真正停，活动时钟会每来一条
  事件续期，pending 永久点亮，完成音/未读不会触发。兜底边界是「活事件本身」：
  时钟只由真实流增量刷新；任何一端停止出流，最多 15s 后恢复正常收尾。
  真出现「事件不停但回合已死」需要服务端心跳/看门狗，不在本次范围。
- **延迟收尾**：真实完成时，如果最后一条事件离结束不足 15s，完成判定最多晚 15s。
  这是止血的既定代价；A（服务端把仍在出流的会话报成活跃）落地后可把 TTL 调回
  一个轮询周期甚至移除否决。

## 排除

- 不改服务端（A 单独一个计划）；不重启、不安装、不部署。
- 不删除活动表条目之外的任何状态；不 push。