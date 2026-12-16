# Codex 会话正文与工具调用交错顺序丢失

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-VN（claimed 2026-12-04T01:34Z）

Plan 2026-12-04。用户样本：节点 `pc-wsl`，项目「风电可微世界模型」，会话
`1795874916-a3f999f9475b`（会话名「风电实现」）。

## 现象

执行过程中，正文与工具调用是交错出现的；回合结束后（重新读落盘块流），所有正文
扎成一段在最前、338 个工具调用全部沉到最底下。实时看到的顺序丢失。

## 根因（已用该会话数据确认）

- 实时路径：`provisionalStreamWriter` 以事件到达顺序写块（`step=-1`），前端按到达序
  渲染，所以执行中是交错的。该会话 seq 543 的 provisional 流水是 50 段 text/tool
  交错（`text 69, tool 7, text 80, tool 2, ...`）。
- 落盘路径：回合结束（与尾刷续跑）时 `BuildTurnBlocks` 把 aux 按 **行号** 插进正文。
  Codex 的正文整轮没有换行，`currentAssistantLine` 对所有事件都返回 1，于是 338 条
  aux 全部落在同一行 —— 编译结果是一整块 3533 字正文 + 全部工具卡。
- 读取与前端（`resolveBlocks` 按 (seq,pos)、`buildAssistantTimelineFromBlocks` 按 pos）
  都忠实呈现存储顺序，不重排。压平发生在落盘编译这一步，不在渲染层。

该会话证据：seq 543 的 final aux 339 条 `line` 全为 1；final 块只有 1 个 text 块。

## 修复

`ExchangeAux` 增加可选锚点 `Offset`（事件发生时正文字节数）+ `OffsetSet`。

- 写入侧在事件发生那一刻取 `(行号, 字节数)`：工具卡（`appendToolAux`，update 沿用开卡
  位置）、思考（`thoughtAnchor`）、plan/todo/compact 全部打上偏移。
- `BuildTurnBlocks`：当且仅当本轮所有 aux 都带偏移时走偏移路径，按 (offset, 到达序)
  稳定排序，在正文里按偏移切口编译 text 块；否则维持原行号路径（历史数据兼容）。
- 尾刷 writer 把偏移平移到增量起点（`offset -= contentAt`，钳 >=0），续跑里迟到的事件
  仍落在自己的位置。

不改真实会话转录，不改前端渲染，不改 provisional 语义。

## 验证

- 单测：偏移交错（无换行正文）、偏移越界/多字节边界、混合锚点退回行号、尾刷增量平移。
- 数据回归：把该会话 seq 543 的 provisional 流水还原成「内容 + 事件偏移」喂给新的
  `BuildTurnBlocks`，块序的 text/tool 段序与 50 段原始事件序逐段一致（363 块 / 50 段）。
  只读取，不改写会话文件。

## 边界

不重启服务、不删数据、不同步前端。历史会话不会回填：旧条目没有 `OffsetSet`，继续按
行号路径渲染（与现状一致）。修复从下一条新写入的回合起生效。