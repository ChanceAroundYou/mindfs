# 任务面板：胶囊合并、输入栏稳定、Router 会话跳转、Agent 选择

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-VU（claimed 2026-12-04T13:27Z）

> Plan 2026-12-04。用户五点：① 输入栏底部胶囊并成两个（完成证据并入执行详情）；
> ② 刚输入时布局跳变（第二行才补齐）；③ 顶栏加「Router 会话」跳转，Router 会话
> 不出现在会话列表，只是展示层过滤；④ 会话顶部不再显示状态标签；⑤ 输入栏加
> AgentSelector，选择传到实际执行侧。

## 约束

- 范围只限任务面板、会话顶栏、输入栏和最小后端支持；不重构无关模块。
- 不删除数据、不改权限模型、不 push、不部署、不重启服务。
- 列表过滤已在 `sessionListWhere()` 完成；本次只加跳转入口，不动可见性判定。

## 改动

1. `TaskInspectEntries`：去掉「完成证据」胶囊；展开「执行详情」时在其内容末尾
   追加完成证据清单（仍以 `loaded && present` 为条件）。`InspectSection` 收敛为
   `run | supervision`。
2. 任务输入栏复用普通会话输入框的布局（`useComposerEditorHeight` /
   `composerEditorInsets`）：控件组（Agent + 工作流 + 附件 + 发送）绝对定位在
   编辑区右下角，单行时与文本同一行、正文在右侧让出控件宽度；折行后控件沉底，
   正文整宽、只在底部让出高度。单行仍是 44px，没有常驻空行。
   前两版「从第一行起预留 44px 控件条」与「控件行放编辑区下方独立一行」**均已
   废弃**：前者让输入框至少两行，后者把控件与正文分列左右，都不是普通会话的形态。
3. `TaskDetailPanel` 顶栏加 Router 会话入口：点按 `GET /api/tasks/{id}/router-session`
   取 key，再走既有 `onOpenSession`，视图与普通会话一致；无 Router 会话时按钮
   置灰。入口用会话列表同款 `SessionTypeIcon`（不写文字、不自绘 SVG），可读名称
   留在 `title` / `aria-label`。不新增后端接口，不改列表查询。
4. `TaskDetailPanel` 顶栏移除任务状态标签（数据与看板卡片状态不变）。
5. 输入栏加 `AgentSelector`：`agents` 从 `AppRootView → TaskDetailPanelGate →
   TaskDetailPanel → ConversationView → ActivityInput` 透传；未选择时不带 agent，
   保持服务端沿用主会话 Agent 的行为。显式选择后随留言提交 `agent`：
   HTTP body → `CreateUserActivityWithAgent` → 用户活动 payload 存储 →
   `beginDirectAgent` / `applyRouteMessageAgent` → `RunDirectActivity`。
   不可用的 agent 显式失败，不静默换人。
6. 手机软键盘遮挡：`useComposerKeyboardReveal` 在输入区获得焦点、且软键盘让
   `visualViewport` 变矮时，连续多帧调用 `alignPanelToBottom`，把输入框与下方
   「执行详情 / 监管记录」一起滚进可视区。只用 visualViewport + 容器实际
   scrollHeight/clientHeight，不做固定高度补偿。

## 针对性测试

| 测试 | 钉住什么 |
|------|----------|
| `task-completion-checklist.test.mjs` | 完成证据不再单独占胶囊，跟随执行详情展开；无记录不渲染 |
| `task-supervision-entry.test.mjs` | 始终只有两颗胶囊、同排、互斥 |
| `task-composer-inline-controls.test.mjs` | 控件组与普通会话同形：绝对定位右下角、单行 44px、正文右侧让位；无独立控件行 / autoGrow |
| `composer-bottom-pin.test.mjs` | 输入区聚焦与 visualViewport 变矮时对齐到面板真实底部（输入框 + 胶囊） |
| `task-router-session-jump.test.mjs` | 顶栏按钮取 key 后复用 onOpenSession；无会话禁用 |
| `task-agent-override.test.mjs` | 选择透传链路与后端 override 语义 |
| `activity-service*_test.go` | agent override 进入直接执行 port；空 override 行为不变 |

## 验证

- `make test-web`、`make test`。
- 手工：任务面板输入单行时编辑区高度与普通输入框一致、控件与文本同一行；
  文字排到右半侧时折行、控件沉底且正文不再被遮挡；输入框底部没有常驻空行。
  手机聚焦输入框、软键盘弹起后，输入框与执行详情/监管记录胶囊都完整可见。
  展开执行详情能看到验收项；Router 入口是会话跳转图标，点开普通会话视图；
  选择 agent 后发送，活动记录带 agent。