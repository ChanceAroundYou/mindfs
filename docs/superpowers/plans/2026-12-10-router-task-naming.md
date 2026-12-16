# Router 负责任务命名

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-XH（claimed 2026-12-10T04:15Z）

- 日期：2026-12-10
- 状态：Implemented（未 push、未部署、未重启）

## 背景

任务默认名原先由前端 `taskTitleFromPrompt` 在新建时生成：规则化压缩首条留言，
最多 10 个显示单位。用户两次否掉这套启发式（先否截前缀，再否整套规则），要求
「把命名功能直接交付给 router，由 router 自己总结留言生成任务名，彻底去掉现在的
自动命名脚本」。

## 方案

- Router 在第一轮用户留言回合已经拿到留言正文（`brief.trigger.user_message`）
  与任务名（`brief.task.name`）。在同一轮里增加一个元数据工具
  `router_rename_task(name)`，不新增 LLM 调用、不改权限配置。
- 显示单位沿用原口径：中文按字，连续英文/数字算 1 个，上限 10；工具层校验并
  在超限时把错误返回给模型（模型可概括后重试，也可放弃命名），不会让超长名字
  进入决策。
- 只有 `brief.task.name` 为空、且触发器是用户留言时才允许调用；事件回合与已有
  名字一律拒绝。应用层再做一次「只有空名字才写」的兜底，用户起过的名字永远不
  覆盖。
- 应用失败只记日志、返回 nil：命名是元数据，不能连累同轮的执行动作。
- 前端删除整套自动命名（常量、函数、测试、验证文档、登记锚点）；新建任务时
  任务名留空，卡片先显示「未命名任务」，Router 第一轮命名后由 `task.updated`
  刷新看板。

## 回退行为

- Router 未启用 / 回合超时 / 模型没调用工具：任务保持未命名（卡片显示
  「未命名任务」），不影响执行。
- 任务建卡时未勾「立即执行」：第一条留言排队，Router 不跑，因此迟迟不会命名，
  直到用户点「立即执行」后的第一轮。

## 文件

- `server/internal/kanban/router_task_name.go`（新增：工具、单位计数、归一化）
- `server/internal/kanban/router_types.go`（`RouterActionRenameTask` + `TaskName`）
- `server/internal/kanban/router_tools_specs.go`（注册工具）
- `server/internal/kanban/router_tools.go`（跨动作校验：单轮一次、名字合法）
- `server/internal/kanban/activity_route_apply.go`（仅空名字时写入，best-effort）
- `server/internal/kanban/router_prompt.md`（规则 22 与工具说明）
- `web/src/app/appTask.ts`、`web/src/app/useTaskComposer.ts`（删除前端命名）
- `web/tests/task-create-panel.test.mjs`（钉住「前端不再自动命名」）
- 删除：`web/tests/task-default-name.test.mjs`、
  `docs/plans/2026-12-10-task-default-name-verification.md`

## 验证

- 定向：`go test ./server/internal/kanban/ -run '…Rename…'` 全绿。
- 全量 kanban：`go test ./server/internal/kanban/... -count=1` 全绿（约 590s）。
- 全量 Go：`make test` 仅 `TestRouterRouteKeepsExplicitWorkflowChoiceOnLegacyPath`
  因 TempDir cleanup 与后台 drive 的既有竞态失败（known flake），单跑即绿；
  其余包全绿。
- 前端：`npx tsc --noEmit` 通过；`make test-web` 353 个文件 / 1317 个用例通过。
- 前端产物已重建（`make build-web`），未安装、未部署。
- 旧任务（如 #181）保留已存的名字，不受影响；只有新建且未命名的任务依赖 Router。

## 边界

未 push、未部署、未重启任何节点。命名逻辑在服务端二进制里，前端静态资源单独
落地不会让新机制生效。