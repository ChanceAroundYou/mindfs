# #296 项目选型验证证据

- 本节点 Run ID：`run-fc5d81e252647615`（`mindfs whoami` 的 `runflow_id`）；测试事件中的 `run-a` 是夹具数据。
- 测试基线 HEAD：`da9fc99e44b71e1dc612ef5532826c922cfcd013`；执行前工作区干净。HEAD 是汇总后的当前版本，不是 #296 功能提交。
- 功能来源：`6c1ac991` 引入项目 effort 选型；`c5b8855b` 修改显式默认选型；`c71dbe71` 引入前端在途排队选型。`38ab1153` 是上一轮新增的回归测试提交；`98f7d174` 是同一测试补丁在当前历史的另一次提交，两者 patch-id 均为 `9b129fac6ec5a6f303aad21e68e8cfcd76f7c8d8`。本证据文档单独提交。

## 复现和结果

以下命令使用隔离夹具和假适配器；没有请求真实模型。

在 `server/`：

```sh
go test -count=1 -v ./internal/kanban -run '^(TestProjectRouterSelection|TestProjectEffortNextTurn|TestProjectEffortUpgrade|TestProjectDefaultModelEffortEventContinuation)$'
go test -count=1 -v ./internal/api -run '^TestProjectEffortCatalog$'
```

原始关键输出（分别退出 0；4/4 和 1/1 通过）：

```text
=== RUN   TestProjectRouterSelection
--- PASS: TestProjectRouterSelection (0.16s)
=== RUN   TestProjectEffortNextTurn
--- PASS: TestProjectEffortNextTurn (0.16s)
=== RUN   TestProjectEffortUpgrade
--- PASS: TestProjectEffortUpgrade (0.07s)
=== RUN   TestProjectDefaultModelEffortEventContinuation
    project_router_selection_test.go:186: simulated requests: first=claude/""/low next=claude/""/high same_session=true; event=task-a/run-a/success processed; calls=2
--- PASS: TestProjectDefaultModelEffortEventContinuation (0.12s)
PASS
ok  mindfs/server/internal/kanban  0.763s
=== RUN   TestProjectEffortCatalog
--- PASS: TestProjectEffortCatalog (0.00s)
PASS
ok  mindfs/server/internal/api  0.325s
```

续轮测试在首个假请求被阻塞时保存 `high`，用新服务实例读回配置，投递两次相同事件，释放首轮并等待自动派发；断言同会话、第二次请求携带 `task-a` 和 `run-a`、事件收据 processed、总调用两次。模型字段空串表示默认模型。测试还断言在途切换 Agent 被拒绝。日志中的 task/run 为合成标识。

在 `web/`：

```sh
node --test tests/project-workspace-layout.test.mjs
npm test -- project-workspace-layout.test.mjs project-workspace.test.ts agent-selector-menu-layout.test.mjs
```

首条退出 1：`Error: Vitest failed to access its internal state`，`# tests 1`、`# pass 0`、`# fail 1`。文件直接导入 `vitest`，不能由 Node 原生测试运行器单独启动。第二条使用仓库 Vitest 配置，退出 0：`Test Files 3 passed (3)`，`Tests 28 passed (28)`；其中 layout 15、workspace 9、selector layout 4。

在仓库根运行 `.venv/bin/python web/tests/project_router_browser.py`，退出 0，关键输出 `390x844 passed`、`1280x800 passed`。浏览器脚本将所有网络路由限制为测试资源，替换项目数据服务；测试指定模型的在途选档排队、回合结束后提交和绑定变更隔离。

## 定位

- 契约：`docs/project-router.md` 项目选型段。
- 前端：`web/src/components/task/ProjectWorkspace.tsx` 的 `projectAgent`；`web/src/components/task/useProjectWorkspace.ts` 的 `selectNext`、`apply`、排队 effect；`web/src/components/action/ActionBarControls.tsx` 的项目 `AgentSelector`；`web/src/components/agent/AgentSelector.tsx`、`useAgentSelector.ts` 的默认模型/档位选择，以及 `agentSelectorUtils.ts` 的 `hasAgentOptions`。
- API 与配置：`server/internal/api/project_router_selection.go` 的 `projectModelCatalog`、`validProjectSelection`；`server/internal/api/http_project_workspace.go` 的 `selectWorkspaceRouter`；`server/internal/kanban/project_router_selection.go` 的 `ProjectRouterConfig`、`selectProjectRouter`、`turnRouterConfig`。
- 事件与请求：`server/internal/kanban/project_dialog_event.go` 的 `PostProjectTaskEvent`；`project_dialog_dispatch.go` 的 `ServeProjectDialog`；`project_context_turns.go` 的配置快照和 `RunRouterTurn` 调用。
- 夹具：`server/internal/kanban/project_router_selection_test.go` 的 `TestProjectDefaultModelEffortEventContinuation`；`project_dialog_event_fixture_test.go` 的 `lcTaskEventAgent`、`lcStartServe`；`server/internal/api/project_router_selection_test.go` 的 `TestProjectEffortCatalog`。浏览器夹具为 `web/tests/project-router-browser.mjs`、`project-router-browser.tsx` 和 `project_router_browser.py`。

## 边界

这次未验证真实节点或真实试点回执。浏览器测试使用指定模型，后端默认模型续轮测试直接保存选档；二者没有联合验证当前前端排队保存与事件同时到达的竞争，也没有浏览器实测默认模型选档。真实任务/Run 的回执由主对话核对。
