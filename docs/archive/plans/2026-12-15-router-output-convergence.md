# Router 输出收敛与收尾门修复

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-ZK（claimed 2026-12-14T18:12Z）, G-ZL（claimed 2026-12-14T23:15Z）

> 本计划为 2026-12-15 批准的收敛版：输出减法、三档进度读、统一 Ask、完成门、Router 消息队列、CLI token 独立删除、路径只读诊断。

## 批次

1. 输出收敛：开场保留；心跳保留检查、默认静默；完成/阻塞/需用户各说一次。
2. 三档进度读：先读结果，没有结果读最近工具调用，两者皆无才允许说没动静。
3. Router 代答与统一 Ask：所有明确回答走同一 answer 入口，记录来源 user/controller/router。
4. Ask/完成门：空失败占位不算有效回复；直连验收不依赖 WorkflowRun。
5. Router 主动消息队列：message_agent 增加最小 durable intent，发前对账，unknown 不自动重放。
6. 认证与路径：独立删除 rotating local CLI token；保留 localGuard、MINDFS_CALLER_TOKEN、control-sync token；路径只读诊断。