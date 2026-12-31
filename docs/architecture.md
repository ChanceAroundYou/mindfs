# 关键架构约束（唯一正文）

> 根 [`AGENTS.md`](../AGENTS.md) 只留每条的一句话摘要与指针；**判据、症状与证据在本文件**。
> 代码注释里以 `AGENTS.md #N` 引用的编号与本文件一致，改编号要同提交更新引用。

## 请求与并发

1. **ws.go 单读 goroutine**：所有 handler 必须 `go h.handleXxx(...)` 异步派发。同步调用会冻结整个连接——一条慢 handler 让该连接上所有请求排队。
   - 守卫：`TestWSRequestHandlersAreDispatchedAsynchronously`（`server/internal/api/ws_dispatch_test.go`）。
2. **Interrupt / Cancel 必须加超时**：SDK 内部用 `context.Background()`，调用方必须包超时，否则取消挂死。定时任务、后台轮询、进程生命周期这类本来就没有请求上下文的地方用 `Background()` 是合法的，不在本条内。
   - 守卫：`server/internal/agent/cancel_rpc_timeout_guard_test.go`。
3. **静态资源不 embed**：`make install` 把前端拷到 `~/.local/share/mindfs/web/`。改前端必须 `make build-web && make install`，只重启服务不会换页面。

## 实例与账户

4. **多账户是配置档，不是安全边界**：API 层不鉴权（用户决策）。`user=` 只分项目/会话/任务库，其余全部共享；共享数据必须用**同一份实例**，不是同一份文件两份实例（两份实例各持 WAL 与缓存，会互相盖写）。`MetaDir()` 按账户解析，`SharedMetaDir()` 不看账户；改路径代码别用错解析器。见 `docs/multi-user-prd.md`、`agent/rules/backend/data-ownership.md`。
   - 项目根下的 `.mindfs` 归程序所有：不在项目目录里造它，也不删它、不改它的名（历史编号 #12，代码注释里的 `AGENTS.md #12` 指这条）。

## 控制面与数据面

5. **控制面只在主节点**：账户表、偏好、节点表在主节点；数据面（项目、会话、任务、文件、agent 池）各机器自有。前端控制面请求用 `controlPath`（不接受 `nodeId`），数据面用 `appPath/appURL + nodeId`。worker 的本地/镜像工作流记录属于数据面，不改变控制面唯一真值：`workflows.json` 仍只由主控权威持有，本地记录永不进入同步、副本应用或 capture。见 `docs/multi-node-control-plane.md`。
6. **旁路状态逐节点拉，合并只能增量**：`appPath` 不传 `nodeId` 会静默打到激活节点。合并不能整体替换——某节点失败时会误清其它节点的状态（小蓝灯这类旁路状态必须逐节点拉再增量合并）。见 `web/tests/cross-node-replying-state.test.mjs`。

## 会话与看板

7. **Task 表达工作目标**：原始要求、执行者、进展、问题、历史和成果围绕同一任务记录。普通任务默认单 Worker 直连；继续或返修优先复用原卡和合适 Session。Workflow 仅在用户指定或复杂编排需要时使用，不能改写用户选项。Run/Node 等执行记录由系统用于恢复与诊断，不要求普通用户管理。当前/目标边界见 [`docs/project-router.md`](project-router.md)。
8. **worktree 会话 repoint**：只有转录仍在 `--worktree-*` slug 下才走 `POST /api/sessions/{key}/repoint`；已在主 slug 时只需清 `related_worktree`。四步顺序不可换：Close → 搬文件 → 换绑定 + 推进游标（同一事务）→ 清归属。乱序会留下指向已删目录的绑定。

## 构建产物

9. **配置读取落在 `./cli/cmd`**，不是 `server/cmd/mindfs-server`。`config.json` 缺省路径 `<config-dir>/config.json`，flag 优先于文件。改错地方等于没修。

## Router 生命周期与成本

- **终态先封副作用**：Task 或 Run 进入 success/cancelled 后，必须在同一事务封调度入口、更新执行代次与绑定校验并关闭旧消息/事件/等待投递；迟到回调不得再打断、发信、写入、领取或复活旧执行。Task、Node、Run、Session、Outbox 和工作树分别对账，不能用一个投影替代事实。
- **事件先判调度性**：观察、心跳和 step 记录不是天然的 Router 触发器。无调度意义的事件不得写成可重试死信或唤醒模型；有效责任不能因预算耗尽被丢弃，必须延后并可恢复。无变化不调用模型。
- **Router 回合材料增量化**：用户原文、背景、事件、现场和引用分层保存；技术重开不得重复业务开场，稳定证据复用而非每轮重发累积 brief。动作按请求号/动作号幂等，不能把自然语言答复和工具动作互相吞掉。
- **Task 不是流程容器**：项目负责人按实际交付组织任务，普通 Task 不应因内部 Runflow、revision 或节点代次而要求用户手工拼接操作。内部仍保留版本校验、证据绑定、迟到回执拒绝、幂等与崩溃恢复。

## 数据流

```
浏览器 ←WS→ ws.go（单读分发）→ usecase 层 → agent pool → claude/codex session
                                                   ↓
                                    session manager（SQLite WAL）
```

节点实例、监听端口、重启权限与「别叫错」清单见 [`docs/node-roles.md`](node-roles.md)。

当前产品约定见[项目负责人与普通任务](project-router.md)，实施顺序及退出条件见[生命周期计划](plans/2026-12-23-task-lifecycle.md)。[12 月 23 日现场分析](analysis/2026-12-23-router-lifecycle-current-state.md)保留当时的观察和复现依据。
