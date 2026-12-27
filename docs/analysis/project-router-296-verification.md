# #296 项目选型验证证据

- 本节点 Run ID：`run-fc5d81e252647615`（`mindfs whoami` 的 `runflow_id`）；测试事件中的 `run-a` 是夹具数据。
- 测试基线 HEAD：`da9fc99e44b71e1dc612ef5532826c922cfcd013`；执行前工作区干净。HEAD 是汇总后的当前版本，不是 #296 功能提交。
- 功能来源：`6c1ac991` 引入项目 effort 选型；`c5b8855b` 修改显式默认选型；`c71dbe71` 引入前端在途排队选型。`38ab1153` 是上一轮新增的回归测试提交；`98f7d174` 是同一测试补丁在当前历史的另一次提交，两者 patch-id 均为 `9b129fac6ec5a6f303aad21e68e8cfcd76f7c8d8`。本证据文档单独提交。

## 在途档位时序修复（本次）

基线 `02ae29cf5fb5b8c6b1c61bedb7abd00eaf9095d5`，工作区干净。此前复核记录仅覆盖后端直接保存，没有覆盖浏览器在途排队；旧浏览器测试明确要求 `writes=[]`。在旧实现上将其改为等待保存后运行 `.venv/bin/python web/tests/project_router_browser.py`，结果退出 1，`Page.wait_for_function: Timeout 3000ms exceeded`，复现同模型 `codex/astra` 从 `high` 选 `medium` 在 pending 时未发写入。

修改 `web/src/components/task/useProjectWorkspace.ts` 的 `selectNext`：当 effort 参数存在且所选 Agent/模型与已生效配置相同时立即调用已有保存接口（包括空模型与空档位）；跨模型或跨 Agent 仍按原逻辑等待空闲，保存成功后刷新回显，失败沿用错误与刷新处理。服务端工作台快照令牌覆盖当前选型，过期请求被拒绝；`server/internal/kanban/project_router_selection.go` 的回合开始快照保证已开始请求不变。实际事件若在保存成功**之前**已取快照，仍用该快照旧值。

双视口隔离浏览器用例 `web/tests/project_router_browser.py` 与 `project-router-browser.mjs`、`project-router-browser.tsx` 使用假数据服务：首轮 `codex/astra/high` pending 时发出 `select_agent(codex, astra, medium)`，保存后在 UI 持续 pending 的情况下模拟事件续轮快照为 `codex/astra/medium`；默认模型 `codex/""/high` 同样写入 `medium`，保存后模拟下一轮快照为 `codex/""/medium`，再验证恢复默认发送空 effort。并验证模拟其他客户端先改配置导致旧 token 被拒、错误提示、他人配置保留；跨模型排队的附带档位、取消、空闲后应用，以及绑定变化丢弃队列。浏览器的下一轮快照是夹具模拟，不是对 Go 服务的端到端调用。

验证：

- `.venv/bin/python web/tests/project_router_browser.py`：双视口 `390x844 passed`、`1280x800 passed`，退出 0。
- `web/`: `npm run typecheck` 通过；`npm test -- project-workspace-layout.test.mjs project-workspace.test.ts agent-selector-menu-layout.test.mjs`：28 通过，0 失败。
- `server/`: `go test -count=1 -v ./internal/kanban -run '^(TestProjectRouterSelection|TestProjectEffortNextTurn|TestProjectEffortUpgrade|TestProjectDefaultModelEffortEventContinuation)$'`：4 通过；`go test -count=1 -v ./internal/api -run '^TestProjectEffortCatalog$'`：1 通过。假适配器输出：`first=claude/""/low next=claude/""/high same_session=true; event=task-a/run-a/success processed; calls=2`。

前端保存和 Go 假适配器分别验证，未联合真实服务或供应商；真实接管回执仍由项目主对话核对。下文保留先前基线和当时的测试范围。

## 2026-12-28 当前基线复核

实际测试 HEAD 为 `caf0e6937ae71979b608af3a0e108006fcc4b021`，与复核快照相同，起始工作区干净。该 HEAD 是 #297 文档提交，非 #296 功能提交。此前报告的 `da9fc99e` 是旧基线；在本报告所列关键选型及测试路径中，差异是 `ProjectWorkspace.tsx`、`useProjectWorkspace.ts` 和 `project-workspace-layout.test.mjs`，由 `ed2fef99` 修改：增加发送中状态、历史合并与刷新时序处理。`selectNext` 的在途排队逻辑仍在。其他列出的关键选型、事件、Go 测试及浏览器夹具路径在两个版本间无差异。基线文件 blob 和各路径最近修改提交见 [blob 清单](project-router-296-blobs.txt)；功能、测试与两次同补丁提交的来源见下文旧基线记录。

重新运行结果（各工具直接输出保存在对应报告中，时间为 UTC，绝对路径已替换）：

| 报告 | 命令与结果 |
|---|---|
| [Go kanban JSON](project-router-296-go-kanban.txt) | `server/`: `go test -json -count=1 -v ./internal/kanban -run '^(TestProjectRouterSelection|TestProjectEffortNextTurn|TestProjectEffortUpgrade|TestProjectDefaultModelEffortEventContinuation)$'`；退出 0，4 通过、0 失败 |
| [Go API JSON](project-router-296-go-api.txt) | `server/`: `go test -json -count=1 -v ./internal/api -run '^TestProjectEffortCatalog$'`；退出 0，1 通过、0 失败 |
| [Vitest 输出](project-router-296-vitest.txt) | `web/`: `npm test -- project-workspace-layout.test.mjs project-workspace.test.ts agent-selector-menu-layout.test.mjs`；退出 0，28 通过、0 失败 |
| [浏览器输出](project-router-296-browser.txt) | 根目录：`.venv/bin/python web/tests/project_router_browser.py`；退出 0，390×844 和 1280×800 两个视口通过 |

离线核对：在仓库中执行 `git rev-parse caf0e693:<路径>`，与 blob 清单逐项比对；查看 Go JSON 中各目标 `Action: run` 与 `Action: pass` 和 `simulated requests` 行，查看 Vitest 汇总及浏览器两个 `passed` 行。原始报告头包含命令、开始时间、基线和退出码。浏览器 fixture 截断外部网络并替换项目服务；Go 使用假适配器。测试中的 `task-a/run-a` 仅是模拟标识。

### 真实任务与回执来源

[mindfs whoami 字段摘录](project-router-296-identity.txt)由本节点只读查询取得：`task_id=task_c4669ddc3a817208`、`runflow_id=run-fc5d81e252647615`，节点为该 Run 的 `implement::0`。这证明本节点身份绑定，不证明事件或供应商响应。

以下为主对话称其于 **2026-12-27 17:09 UTC** 通过 `project_inspect` 查询的摘录，本节点未独立复查原始回执：

- #296 的任务 `task_c4669ddc3a817208`、Run `run-fc5d81e252647615`；runs 为 `current_binding=1`、`revision=7`。preflight 为 `owner=project`、`bound`、`active`、`generation=2`、`main_same_generation=true`。
- nodes 中 `implement::0` 于 `12:08:00.929086762Z` 为 success。
- wake：`taskwake_1c985394eadf0e3b`（review）→ `dialog:pmsg_9f450fa64581d531`，`12:08:02.979225351Z` received、`12:08:02.994952776Z` consumed、`12:10:00.791453934Z` processed。
- `router-event:revt_1600e37a55d8e411` → `dialog:pmsg_27d66c6911b67783`，`12:15:13.507145127Z` processed。
- 本次 `router-event:revt_453b1214fc6fd720` → `dialog:pmsg_9b899c0066fc63bf`，`17:08:52.961968157Z` consumed；摘录时尚非 processed。`router_capabilities` 记录该轮请求 `codex/gpt-6.3-astra/high`，不是供应商实际响应。

真实接管与事件状态以上述主对话查询为据；默认模型在途改档及下一次请求使用新档位由隔离测试证明。真实供应商实际响应和前端排队保存与事件同时到达的竞争仍未验证。

## 旧基线复现和结果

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

下述真实回执来自主对话查询摘录，本节点没有独立取得原始回执。浏览器测试使用指定模型，后端默认模型续轮测试直接保存选档；二者没有联合验证当前前端排队保存与事件同时到达的竞争，也没有浏览器实测默认模型选档。真实任务/Run 的回执由主对话核对。
