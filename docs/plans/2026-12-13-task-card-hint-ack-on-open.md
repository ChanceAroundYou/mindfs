# 任务卡提示：首次打开即已读

> Scope IDs: G-YW（claimed 2026-12-12T16:42Z）

## 背景与取证

- 用户反馈（task-197）：任务卡上的各类提示应在首次点击打开后自动消失；此前修过一次仍未解决。
- 上一轮 `fa49d04f`（#196「完成提示跨设备已读」）只改会话列表 `web/src/shared/unreadCompleted.ts`，
  看板任务卡从未纳入，所以「改过一次、问题还在」。
- 两条开卡路径 `handleSelectKanbanTask`（项目看板）与 `openWorkspaceTaskDetail`（工作台）
  都不写任何「已读」状态；`TaskCardRows` 无条件渲染徽标 / attention / 正文预览 / 结果摘要，
  于是每次加载、每次导航都重新出现。

## 方案

- 新增 `web/src/components/task/taskCardAck.ts`：`localStorage` 账本 + `useSyncExternalStore`，
  按稳定身份记账（稳定 todo id、结果文本框、正文布尔）。
- 两条开卡路径在打开时调用 `ackTaskCard(task)`，把当前提示并入已读集合。
- `TaskCardRows` 按账本过滤：待办/提醒徽标、attention、正文预览、结果摘要都以 ack 为门。
- 语义：新的提问/审批/attention 会拿到新 id，因而重新亮起；结果文本变化也重新亮起；
  仅当前浏览器生效，不落服务端、不跨设备（与 #196 的完成回执区分）。
- 例外（用户裁决）：问号类提问（worker_ask / router_question）不因「打开过卡片」退场——
  打开不等于回复。它们只随服务端派生状态消失（ask_user_waiting 解除 / question 置
  answered / 换新 id）。其余提示（attention、正文预览、结果摘要、审批/alert 徽标）仍开卡即已读。

## 验收

- 单测 `web/tests/task-card-hint-ack.test.mjs`：行为层（ack/filter/isResultAcked/持久化）
  + 集成层（TaskCardRows 各提示以 ack 为门、两条开卡路径都 ack）。
- 真实浏览器（agent-browser）点击真实 `TaskCardRows`：四类提示 1 → 0，reload 后仍为 0。
- 整站 e2e `e2e/test_kanban_task_hint_ack.py`（真实浏览器 + 后端种子数据 + 真实看板页面）：
  四类提示首次打开后消失、卡结构仍在；新提问/审批/attention/结果变化刷新后重新亮起，
  正文预览保持已读；结果文本未变不重亮。变异验证：禁用 `ackTaskCard` 后该 e2e 变红。