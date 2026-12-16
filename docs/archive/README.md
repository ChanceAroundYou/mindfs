# 文档归档

> 本目录保存**已完成或已过时**的历史文档，仅作证据留存，**不作为当前规则、计划或指令来源**。
> 当前规则见 [AGENTS.md](../../AGENTS.md) 与 [docs/agent/rules/README.md](../agent/rules/README.md)；Active 计划的判据见 [docs/plans/README.md](../plans/README.md)。

## 去向

| 目录 | 装什么 | 规模 |
|---|---|---|
| `plans/` | 已完成的执行计划原文 | 209 |
| `specs/` | 已完成的设计稿原文 | 17 |

- **计划完成即搬进 `plans/`**，判据是「实现提交已落地」；「未部署 / 未 push」不算剩余动作（部署与发布是独立运维步骤）。真正未落地的实现留在 `docs/plans/`。
- 逐份清单用 `ls docs/archive/plans/`；**已完成项的台账在 [../plans/PLAN_HISTORY.md](../plans/PLAN_HISTORY.md)**（Scope、实现提交、验收结论、部署状态）。本文件不逐份登记，避免与台账双份漂移。

## 约定

- 归档一律用 `git mv` 保留历史；不要直接删除。
- 搬动时同步三件事，缺一即红：① `docs/upstream-customizations.yaml` 里的文件路径；② 该文件被别的组用 `anchors: path:substring` 钉住时的锚点路径；③ 指向它的相对链接。
- 已单独登记、受 `check-upstream` 锚点保护的一次性报告与进度记录留在原位，只加归档横幅（见文末）。
- 恢复某份文档：`git mv` 回 `docs/plans/`，确认相对链接、yaml 路径与 `make check-upstream`。

## 目录沿革

`docs/superpowers/` 已于 2026-12-17 取消：它的 `plans/` 与 `specs/` 全部并入本目录的 `plans/` 与 `specs/`，不再有两套计划树。归档前的旧路径形如 `docs/superpowers/plans/…`、`docs/archive/superpowers/plans/…`，现在一律是 `docs/archive/plans/…`。

## 已登记、保留原位的历史文档

- [PROGRESS.md](../../PROGRESS.md) — 2026-12-14 回合收口修复进度记录（G-ZF）。
- [HANDOFF_ANALYSIS.md](../../HANDOFF_ANALYSIS.md) — 2026-12-15 handoff 核实报告（G-ZP）。
- [HANDOFF_ANALYSIS_2.md](../../HANDOFF_ANALYSIS_2.md) — 同基线完整版核实报告（G-ZP）。