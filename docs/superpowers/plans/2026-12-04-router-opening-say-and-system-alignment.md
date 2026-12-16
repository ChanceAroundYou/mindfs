# 任务面板：系统行左对齐、去掉空占位、Router 先回复再交付

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-VL（claimed 2026-12-03T17:38Z）

> Plan 2026-12-04。用户两点：① 任务面板里「系统」等不要居中，和其他条目一样；
> ② 不要显示「正在回复中」这种占位，没有消息就不占位；并且 Router 收到消息后应先
> 回复一段话再执行（先说明「收到、理解成什么、准备怎么派发」，再真正派发）。

## 背景与取证

- 系统行居中：`ActivityMessage.tsx` 的 `isSystem` 分支用 `systemMessageStyle`
  （`alignItems:center`）+ `systemTextStyle`（`textAlign:center`）；提醒与 Agent
  回复已统一用左对齐的 `agentMessageStyle`。另有 composer 上方的 `disabled` /
  `prompt-pending` 提示条也居中。
- 空占位：后端在用户发送时同步插入空 `agent_reply`（pending）并广播
  （`dispatchRoutedUserActivity`），前端对非用户、空正文、pending/running 的行回退
  i18n `task.activity.replyPending` / `replyRunning`，页脚无条件渲染，于是出现
  「正在回复中」。
- 先回复再执行：顺序机制已具备（`ApplyRouteActions` 按 Seq，第一条 say 消费同步
  占位），但同一决策带执行/监管动作时 `routeSaySuppressedByHandoff` 丢弃所有
  `progress` 的 say，prompt 也没有「派发前必须先说一句」的规则。纯 UI 无 Router
  文本来源，必须在 Router 层做。

## 改动

1. **系统行**（`web/src/components/task/ActivityMessage.tsx`）：`isSystem` 改用
   `agentMessageStyle` 骨架 + 统一 `footerStyle`；正文 `systemBodyStyle` 保留
   12px 次要色但 `textAlign:left`。`ConversationView.tsx` 的 `disabled` /
   `prompt-pending` 提示同样左对齐。
2. **空占位**：`ActivityMessage` 对非用户、空正文、pending/running 的行直接
   `return null`；删掉两个 i18n 占位键与 `conversation-view.test.mjs` 的对应断言，
   新增 `activity-placeholder-hide.test.mjs`。
3. **Router 开场白**：
   - `router_prompt.md` 规则 4 增加「先回复再交付」：带执行/监管动作的回合必须先写
     一条 `router_say(purpose="chat")` 复述目标并说明交给谁；规则 12 的抑制措辞改为
     「开场白以外的重复 progress」。
   - `activity_route_say.go`：新增 `isOpeningSay`（按决策内容定位第一条 say），
     `routeSaySuppressedByHandoff` 只抑制非首条 say。
   - `router_action_turn_shape.go`：`normalizeRouterActionOrder` 把 say 提到所有
     执行/监管动作之前，ask_user 仍排最后（与原规则一致）。
   - 不做「无 say 就拒绝执行」：整决策 rejected 会回落旧路径，反而绕开 Router。

## 针对性测试

| 测试 | 钉住什么 |
|---|---|
| `router_action_turn_shape_test.go::TestNormalizeRouterActionPutsSayBeforeExecution` | say 先于执行/监管，多条 say 保持相对顺序，ask_user 仍最后 |
| `activity_route_opening_say_test.go::TestRouteOpeningSaySurvivesHandoff` | 派发轮首条 say 可见，其余 progress 仍隐藏 |
| `activity_route_opening_say_test.go::TestRouteOpeningSayIsContentBased` | 重放时按决策内容而非应用状态判断开场白 |
| `activity-attention-inline.test.mjs` | 系统行左对齐、正文仍 12px 次要色 |
| `activity-placeholder-hide.test.mjs` | 空 pending/running 行不渲染，正文到达后出现 |
| `activity-meta-pill-unify.test.mjs` | 系统行也走同一页脚与胶囊，不许挂 opacity |

## 验证

- `make test`（Go）、`make test-web`（前端）。
- 隔离实例（`XDG_CONFIG_HOME` + 独立端口）发一条会派生 workflow 的留言：
  时间线顺序为 user → Router 开场白 → 执行/节点回复；发送瞬间不再出现
  「正在回复中」；系统事件左对齐。