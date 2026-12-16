# 文档归档

> 本目录保存**已完成或已过时**的历史文档，仅作证据留存，**不作为当前规则、计划或指令来源**。
> 当前规则见 [AGENTS.md](../../AGENTS.md) 与 [docs/agent/rules/README.md](../agent/rules/README.md)；Active 计划的判据见 [docs/plans/README.md](../plans/README.md)。

## 去向

| 目录 | 装什么 | 规模 |
|---|---|---|
| `plans/` | 已完成的执行计划原文 | 209 |
| `specs/` | 已完成的设计稿 / PRD / 方案原文 | 23 |
| `analysis/` | 一次性的核实报告、根因定位、决策记录、进度记录，以及脚本产物证据 | 10 |

- **计划完成即搬进 `plans/`**，判据是「实现提交已落地」；「未部署 / 未 push」不算剩余动作（部署与发布是独立运维步骤）。真正未落地的实现留在 `docs/plans/`。
- 设计稿 / PRD 进 `specs/`；**只服务某一次核实或决策**的报告进 `analysis/`。仍在被代码或规则当现行契约引用的文档不归档（例：`docs/multi-user-prd.md`、`docs/multi-node-control-plane.md`、`docs/ios-shell.md`、`docs/mirror-update-source.md`）。
- 逐份清单用 `ls docs/archive/<dir>/`；**已完成项的台账在 [../plans/PLAN_HISTORY.md](../plans/PLAN_HISTORY.md)**（Scope、实现提交、验收结论、部署状态）。本文件不逐份登记，避免与台账双份漂移。

## 约定

- 归档一律用 `git mv` 保留历史；不要直接删除。
- **脚本产物不入库**：会被重跑的生成物（例：dispatch 冒烟收据）搬进 `analysis/` 留证，产物目录进 `.gitignore`。
- 搬动时同步四件事，缺一即红：① `docs/upstream-customizations.yaml` 里的文件路径；② 该文件被别的组用 `anchors: path:substring` 钉住时的锚点路径；③ 指向它的相对链接（含代码与测试注释里的路径文本）；④ 归档横幅里的自述位置。
- 仍在 `docs/` 下、但只作历史证据的文档保留原位并加 `> **ARCHIVED**` 横幅，例如 [../analysis/2026-12-11-kanban-task-failure-triage.md](../analysis/2026-12-11-kanban-task-failure-triage.md)；要搬就整份搬进本目录，不要只改横幅。
- 恢复某份文档：`git mv` 回原目录，确认相对链接、yaml 路径与 `make check-upstream`。

## 目录沿革

`docs/superpowers/` 已于 2026-12-17 取消：它的 `plans/` 与 `specs/` 全部并入本目录的 `plans/` 与 `specs/`，不再有两套计划树。归档前的旧路径形如 `docs/superpowers/plans/…`、`docs/archive/superpowers/plans/…`，现在一律是 `docs/archive/plans/…`。

## 根级历史件的归宿

同日取消两个根级历史件与 `docs/AGENTS.md`：`PROGRESS.md` → `analysis/turn-closure-progress.md`、`HANDOFF_ANALYSIS.md` / `HANDOFF_ANALYSIS_2.md` → `analysis/handoff-analysis{,-2}.md`；仓库根只留 `README.md`、`README.zh.md`、`CHANGELOG.md`、`release-notes.md`、`AGENTS.md`。`docs/AGENTS.md` 改名 `docs/node-roles.md` —— 嵌套的 `AGENTS.md` 会在 docs/ 子树里被当成第二份项目指令，与「根 `AGENTS.md` 是唯一指令入口」冲突。