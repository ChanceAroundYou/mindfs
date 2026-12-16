# 运行视图收口：节点级执行图 · 安静默认 · 完成判定简化

> Scope IDs: G-UU / G-UV（claimed 2026-12-03T02:48Z）

## 背景

看板任务详情页的运行视图过去把每个节点的输入/输出明细铺开，时间线不可读；状态投影把
cancelled/unknown 当成失败，导致实际已完成的任务（例：#142，多个节点复用同一会话）看起来
全是「失败/未知未完成」。S1 已交付节点级执行图（见提交 `cd760f64`）。本计划收口剩余两段：
S3 已交付，S2（并行执行）另立计划
[`2026-12-03-parallel-readonly-branches.md`](../../../superpowers/plans/2026-12-03-parallel-readonly-branches.md)，默认关闭。

## 目标

1. 运行视图只到节点级；节点详情只给会话入口，明细留在会话里。
2. 任务卡与对话流按「需要你 / 诊断 / 进度」三层显示：只有需要用户动作的事件出卡片；
   自愈过程折叠进「诊断 (N)」，不标红；进度静默。
3. 完成判定分三态 `done | needs_you | blocked`：没有声明契约时按图结构合成隐式契约；
   机器判不了、只能由人确认的缺口不进补做循环、不让任务判失败。

## 任务

### S1 运行视图节点级（已完成，`cd760f64`）

- 执行图竖向分层，限制 320px 高度并内部滚动。
- 节点详情只列会话入口（同一会话可被多个节点复用）。
- cancelled / unknown 不再算失败；任务完成但本轮未收尾时并列说明。

### S4 完成判定简化

- `CompletionStatus` 增加 `needs_you`；报告增加 `contract_source` / `needs_user`。
- 无声明契约时按图结构合成隐式契约（全节点终态 + agent 节点 done 且非 unverified）。
- unverified / unknown / cancelled 只进 needs_you，不触发补做、不让任务判失败。
- 前端完成清单加中性「待确认」标签，不改告警色。

### S3 安静默认

- `task_activities` 增加 `class`（needs_you / diagnostic / progress，空串等价 needs_you）。
- 任务卡角标只取 needs_you 层；诊断与进度不出卡片。
- 对话流把 diagnostic 折进默认收起的「诊断 (N)」，渲染时 severity 归一为 info；
  progress 不进入可见列表。
- 逐写入方登记层级：人工门/审批/真正 blocked/完成证据待确认/投递失败/条件求值失败
  → needs_you；补做轮、复核结论、额度等待、节点路线调整、动作被拒、人工门拒绝回执
  → diagnostic；复核中提示 → progress。
- 动作组合被白名单/形状校验拒掉时自动重跑一次（校验错误附在 brief 后）；修好照常
  应用，仍失败只留一条 info 级诊断说明，不再整轮标红。
- 节点静默超时复用既有监管链（G-NQ）：直连回合水位 10 分钟不动允许重开一次，之后
  只剩 notify/escalate；工作流节点停摆经两次空闲观测后发 `run_stalled`，当轮工具提供
  retry_node / cancel_node（跳过下游）/ cancel_run（停止）/ escalate。本轮不重复实现。

## 验收

- `go test ./server/internal/kanban -count=1` 全绿。
- `npx vitest run` 全绿（含新增 `web/tests/activity-quiet-default.test.mjs`）。
- 任务卡投影测试：更晚、severity 更高的诊断行不顶掉 needs_you 提醒。
- 完成判定测试：隐式契约 + unverified 停 `needs_you`，不写 blocked、不触发补做。

## 非目标

- S2 真并行执行（后续，默认关闭的 feature flag）。
- 改动任何调度判定；`class` 只影响展示与投影。