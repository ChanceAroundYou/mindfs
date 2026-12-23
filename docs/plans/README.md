# Plans 目录约定

> **目录即真值**：`docs/plans/` 里只放 **Active** 计划——一份计划文件在这里，就代表它仍有剩余动作。
> 完成的计划必须搬走：计划原文进 [docs/archive/plans/](../archive/plans/)，设计稿进 [docs/archive/specs/](../archive/specs/)。
> 本文件不列计划、不写摘要，只定义这套约定。**Active 没有第二份清单。**

## 当前问题文档入口

Router、Workflow、消息投递、Outbox、终态和成本故障的统一定位见 [`../analysis/2026-12-23-router-lifecycle-current-state.md`](../analysis/2026-12-23-router-lifecycle-current-state.md)。它是分析证据与实施映射，不替代产品基线或 Active 计划。

- **Active 只由位置决定。** 不要从文件名、文内未勾选的清单、或计划自己的 `状态：` 行推断——这三者都会陈旧（TDD 计划的 Step 1 常常永远不勾；`状态：` 行停在认领当天）。看它在哪个目录。
- **完成即搬走。** 实现提交落地后，把计划 `git mv` 到 `docs/archive/plans/`，同一提交里更新 `docs/upstream-customizations.yaml` 的路径与锚点，并在 [PLAN_HISTORY.md](PLAN_HISTORY.md) 台账加一行。
- **「未部署 / 未 push」不算剩余动作。** 部署与发布是独立运维步骤（本机重启仅用户执行、push 需授权），不由计划自身持有。把它算作 Active 会让计划永不完成——这正是本索引此前涨到 26 条、19KB 的原因。
- **算剩余动作的**是尚未落地的实现：文里明写「未动工」「尚未实现」「下一步是把 X 收进 Y」。

## 计划文首自述

新计划文首写两行：

```
> Scope IDs: G-XX（claimed …）
> 状态：Active
```

组号必须先登记再写（`scripts/scope-id claim` 取号）；`make check-upstream` 的断言 7 校验计划里写下的组号在 `docs/upstream-customizations.yaml` 里存在。

## 本目录的另外两份文件（台账，不是计划）

- [PLAN_HISTORY.md](PLAN_HISTORY.md) — **完成台账**：每条已完成计划的 Scope、实现提交、验收结论、部署状态。合上游时回查「哪些定制已完成、进了哪个 tag」看这里。
- [DEPLOY_HISTORY.md](DEPLOY_HISTORY.md) — **部署与发布历史**，其顶部是当前部署状态。

## 归档侧

- [docs/archive/README.md](../archive/README.md) — 归档约定与去向说明。
- `docs/archive/plans/` — 已完成计划原文。
- `docs/archive/specs/` — 设计稿原文。
- 归档里的文档一律是历史证据，不是当前指令；它们的 `状态：` 行可能仍写着旧值，**以位置为准**。