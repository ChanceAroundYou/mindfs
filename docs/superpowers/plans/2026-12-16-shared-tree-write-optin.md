# 共享主树写节点节点级并发 opt-in

> Scope IDs: G-WTA（claimed 2026-12-16T09:49Z）

任务：为共享主树上的工作流写节点增加节点级显式 opt-in 参数，允许同一任务内的
显式声明节点跳过任务级串行锁、共享物理树写锁；默认行为与全局缺省保持不变。

## 背景

共享主树（未设置独立 worktree）的任务当前由两层写锁保护：

1. 任务级串行锁 `WriterGate.Acquire(ctx, taskID, "")`：同任务内写节点逐个执行；
2. 物理树共享锁 `WriterGate.AcquireWorkspaceShared`：任务之间可并行，但与合并/
   收尾/留言投递的独占锁互斥。

因此同一任务里真正并行的多个 `writes_workspace=true` 分支会被任务级锁串行化。
本次只增加节点级 opt-in，让图作者可以显式为互不冲突的并行写节点声明并发；不改
任何现有工作流的默认行为，也不改 `workflow.parallel_main_tree` 的默认值。

## 设计

- 节点参数名：`params.concurrent_shared_tree_write`（bool，默认 false）。
- 生效条件：`writes_workspace=true`、非独立 worktree（`worktree != independent`）、
  未被 `plan_mode=true` 改为只读，且全局 `parallel_main_tree=true`。
- 缺省、非 bool、拼写错误或其他非法值一律回落 false，保持现有串行行为。
- 开启后该节点跳过任务级 `(task, "")` 串行锁，但仍获取物理树共享锁：
  - 同任务多个 opt-in 写节点可以并发；
  - opt-in 节点与默认节点互不阻塞；
  - 同任务默认写节点之间仍串行；
  - 合并/收尾/留言投递的独占写锁仍与所有共享写节点互斥；
  - `workflow.parallel_main_tree=false`（kill switch）时 opt-in 不生效，所有写节点
    回到独占锁串行；
  - 只读节点与独立 worktree 节点路径不受影响。

## 验收

- 现有共享主树串行/并发/总开关测试保持全绿。
- 新增测试钉住：参数解析与回落、同任务双 opt-in 并发、opt-in 与默认节点混用语义、
  kill switch 优先级、独占写者互斥、取消等待不泄漏许可。
- `go test -race ./server/internal/kanban`、`make test`、`make check-upstream` 通过。
- 更新 `docs/upstream-customizations.yaml` 的 G-MB 条目与新增 Scope 组登记，
  更新节点参数文档及 patch-apply 使用说明。

## 约束

- 不改全局缺省、不改现有工作流默认行为。
- 不推送、不部署；等用户决定发布/灰度。