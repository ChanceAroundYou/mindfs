# 会话提问卡：列表问号亮着时刷新后仍可作答

> Scope IDs: G-SW（claimed 2026-11-29T09:11Z）

## 背景与取证

2026-11-29 用户反馈：会话 `1795153550-b2ba5c5c4723`（pc 节点，root `llm-deploy`）在列表里
一直显示 ask 徽标，但打开会话完全看不到问题、也点不到提交。

Playwright 实测与转录取证：

- `.blocks.jsonl` seq 170 pos 229 是 `ask_user`，`status: "running"`，问题为 Rust 工具链授权，`meta.answers` 缺失；
  seq 171 是用户随后发的一句普通文本 `完成了么？需要我做什么？`。
- 列表徽标读会话行持久化的 `aux_flags.ask_user_waiting`；卡片活跃态却读
  `session.pending`（StreamHub 进程内状态），且 `findActiveAskUserCallId` 遇到任何
  `user_text` / `assistant_text` 立即返回空。
- 刷新/服务重启后 `pending` 丢失，但 `aux_flags` 仍在 → 列表「有 ask」、卡片 `active=false`
  → `AskUserQuestionCard` 进入 `closed`、折叠、输入禁用、提交不可用。

## 根因

提问卡活跃态与列表徽标不同源，且被时间线尾部普通文本截断。

## 修复

- `findActiveAskUserCallId` 改收持久化的 `askWaiting`，只按 tool_call 自身 status/questions
  从后往前找最新未答的一问；不再因 `user_text` / `assistant_text` 提前退出。
- `SessionViewer` 用 `session.aux_flags.ask_user_waiting` 驱动，与列表徽标完全同源；
  `sessionViewerTypes.SessionItem` 补上 `aux_flags` 字段。
- 新增 `web/tests/session-viewer-ask-active.test.mjs` 钉住：尾部文本不截断、标记为假必须关闭、
  已收口/无问题/非 ask 不活跃、`toolUseId` 回退，以及 `SessionViewer` 不再用 `pending`。

## 验证

- 新测试先红后绿；相关 Web 测试与全量 Web 测试通过。
- Playwright 用 worktree 构建产物替换线上静态资源（仅浏览器路由，不改生产服务），
  对 pc 会话把 `aux_flags.ask_user_waiting` 临时置真以复现截图时刻：
  - URL 保持 `root=llm-deploy&session=1795153550-b2ba5c5c4723`；
  - 卡片 `data-state="waiting"`，问题与三个选项可见；
  - radio/textarea 未禁用；选择一个选项后 `Submit answer` 变为可点击（未实际提交）。