# 共享主树写节点并发 opt-in（`concurrent_shared_tree_write`）

> 状态：后端已实现（Scope: G-WTA）；本轮未加前端勾选项，需通过工作流 JSON / typed patch 写入参数。

## 参数

节点 `kind: "agent"` 的 `params` 新增可选布尔参数：

```json
{
  "writes_workspace": true,
  "concurrent_shared_tree_write": true
}
```

- 参数名：`concurrent_shared_tree_write`
- 类型：bool，默认 `false`
- 缺省、显式 `false`、非 bool（字符串、数字、null）、拼写错误或其他非法值一律按
  `false` 处理，保持现有串行行为。
- 只在以下条件**全部**满足时生效：
  1. 节点是写节点（`writes_workspace=true`，且未被 `plan_mode=true` 改为只读）；
  2. 节点没有使用独立 worktree（`worktree != "independent"`）；
  3. 全局 `workflow.parallel_main_tree` 为 `true`（默认值，未改动）。

## 语义

未开启 `parallel_main_tree` kill switch（默认）时：

| 节点组合（同一任务、共享主树） | 行为 |
|---|---|
| 默认写节点 + 默认写节点 | 仍由任务级写锁串行（默认行为不变） |
| opt-in 写节点 + opt-in 写节点 | 都跳过任务级写锁，共享物理树写锁下并发执行 |
| opt-in 写节点 + 默认写节点 | 互不阻塞；默认写节点之间仍互相串行，opt-in 不参与该串行 |
| opt-in 写节点 + 其他任务的写节点 | 仍按物理树共享锁允许跨任务并行，与之前一致 |
| opt-in 写节点 + 合并/收尾/留言投递（独占写者） | 独占写者仍等待所有共享写者（含 opt-in）退出后才能进入 |

关闭并行总开关（`workflow.parallel_main_tree=false`，或启动 flag
`-workflow-parallel-main-tree=false`）时，所有共享主树写节点（包括 opt-in）
回到独占物理锁串行，opt-in 不能绕过开关。

只读节点（不取写锁）与独立 worktree 节点（各自树独占）的路径不受此参数影响。

## 危险提示

同一任务、共享主树、未使用独立 worktree 的节点共用**同一个 git checkout**。
opt-in 只是放宽调度器串行，不会提供文件级隔离或合并机制：

- 同任务两个 opt-in 节点（以及 opt-in 与默认节点）可能同时修改同一文件、
  同一生成目录或同一 git 索引；后果包括互相覆盖、丢改动、`git add/commit` 抢
  index.lock 失败、工作区状态错乱。
- 因此只应对**写入集合互不相交**的节点开启该参数，例如每个 lane 只写自己独占的
  输出目录/文件，且不在节点内并发执行跨 lane 的 git 操作。
- 需要强写隔离时，改用节点的独立 worktree（`params.worktree = "independent"`），
  不要用本参数替代；独立 worktree 的产出会走现有合并机制回主树。
- 该参数不会绕过合并、收尾、留言投递等独占写锁。

## 如何在图上开启（JSON / patch-apply）

本轮前端节点编辑器没有新增勾选项，但未知 `params` 会被保留；可用 CLI typed patch
修改草稿：

1. 读取当前工作流，复制目标节点的完整定义（`id` / `name` / `kind` / `params`）：

   ```bash
   mindfs workflow get <workflow-id> --root <project-root> --node <node>
   ```

2. 在目标节点的 `params` 中增加 `"concurrent_shared_tree_write": true`，保留原有全部
   字段（`update_future_node` 是**整节点替换**，漏字段会丢失原配置，例如 `prompt`、
   `agent`、`model`、`writes_workspace`）。

3. 写 patch JSON（示意，`node` 需用第 1 步取得的完整节点）：

   ```json
   {
     "operations": [
       {
         "id": "enable-concurrent-shared-tree-write",
         "op": "update_future_node",
         "node": {
           "id": "lane-a",
           "name": "lane-a",
           "kind": "agent",
           "params": {
             "agent": "claude",
             "prompt": "……原 prompt……",
             "writes_workspace": true,
             "concurrent_shared_tree_write": true
           }
         }
       }
     ]
   }
   ```

   图上有多个节点需要开启时，在 `operations` 里每个节点加一条操作，每条使用唯一
   `id`。

4. 先校验再应用（`--file -` 可从 stdin 读）：

   ```bash
   mindfs workflow patch-validate <workflow-id> --file optin-patch.json --node <node>
   mindfs workflow patch-apply <workflow-id> --file optin-patch.json --node <node>
   ```

5. `patch-apply` 只改草稿，不影响已发布版本与运行中的 Run；确认 diff 后发布草稿让
   后续新 Run 生效：

   ```bash
   mindfs workflow publish <workflow-id> --scope project
   ```

如果 patch 写不出来，也可用 `mindfs workflow get <id>` 取完整图、本地改 `params` 后
用 `mindfs workflow replace <id> --file <full-graph.json> --revision <R>` 整图替换
（同样只改草稿）。

撤销：把该节点 `params.concurrent_shared_tree_write` 删除或设为 `false` 并重新发布；
无需改全局配置。