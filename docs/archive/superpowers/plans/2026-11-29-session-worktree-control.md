# 会话标题栏 Worktree / 工作区控制

> Scope IDs: G-SS（claimed 2026-11-29T06:11Z）

## 背景

会话的 worktree 生命周期散落在项目级弹层与看板任务里；会话运行时 cwd（`Session.WorkDir`）只能从标题栏 ⋯ 菜单深处的「修改目录」改。用户明确要求：一个按钮放在会话标题栏、对话历史左侧，操作当前选中会话，覆盖新建 / 切换 / 关闭 / 合并 worktree 与 cwd 切换；现有「修改目录」迁入并修好「迁入 worktree 后 cwd 不实时变」的缺陷；新建的 worktree 是会话私有，不登记成项目 root。

## 三个真实缺陷

1. `BroadcastSessionMetaUpdated` 的 payload 没有 `work_dir`，前端 merge 分支等不到覆盖。
2. `handleSessionRepoint` 只发 `session.repointed`（仅失效转录缓存），从未发 `session.meta.updated`。
3. `RepointSession` 只清旧 `related_worktree`，目标为 linked worktree 时不记新归属。

修法：抽出 `sessionMetaPayload` 并加入 `work_dir`；由 `RepointSession` 本体通过可选 Registry 能力广播 `meta.updated`（所有调用方受益）；repoint 命中 linked worktree 时 `RecordRelatedWorktree`。

## 方案

- 后端新增 `GET/POST /api/sessions/{key}/worktree`，`usecase/session_worktree.go` 编排四类动作；复用 `gitview` 的 ListWorktrees / InspectWorktree / CanMergeCleanly / MergeBranch / RemoveWorktree / MigrateWorktreeUploads / ClassifyWorktreeRemoveBlockers。
- 关闭 / 合并只允许本会话拥有或无人占用的 worktree；源路径必须命中 ListWorktrees；脏工作区默认拒绝，force 保留分支；合并先干跑判定，冲突带文件清单且不改主 checkout。
- 前端标题栏按钮（`WorktreeIcon`）打开 portaled `PanelShell` 面板，含当前 cwd 卡片、新建表单、worktree 列表（进入 / 关闭 / 合并）与复用 `SessionDirectoryPicker` 的任意目录切换；⋯ 菜单的「修改目录」删除。
- 状态经 WS `session.meta.updated` 实时更新，动作返回值原地刷新面板。

## 验收

- Go：`sessionMetaPayload` 含 `work_dir`；快照状态、他人占用拒绝、干净关闭+广播、dirty 需 force、合并冲突带文件且不动主 checkout。
- Web：按钮在 history 左侧、面板 portal 到 body、视图不直接 import 数据 services、i18n 双语齐备；迁移后 ... 菜单不再含 repoint。
- 门禁：`make test` / `make test-web` / `make build-web` / `make check-upstream`；隔离实例端到端演练四动作。
