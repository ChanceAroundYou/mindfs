# 2026-12-09 dispatch 跨节点冒烟的收据（证据留存）

这批 `*.receipt.json` 是 `scripts/dispatch-live-smoke.sh` 的输出（默认写到 `docs/dispatch/receipts/`），
按 harness 与节点分文件。它们记录当时四个节点（本机 / wsl / pc / fn）的 dispatch 实际回执，
以及两份当时的不可达/隔离结论（`cross-node-hasee-unreachable`、`cross-node-pcwsl-isolated`）。

搬走的原因：收据是**脚本每次运行都会重写的产物**，留在 `docs/dispatch/receipts/` 会让工作区
常年脏着，也会把一次冒烟的结论误当成现行状态。所以：证据归档到这里，产物目录进 `.gitignore`；
下次跑冒烟会重新生成 `docs/dispatch/receipts/`，不再入库。

契约与未完成部分（方案 D、H1/H2）仍看 [`../../../dispatch/cross-node-design.md`](../../../dispatch/cross-node-design.md)。