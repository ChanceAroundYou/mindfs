# 文档归档

> 本目录保存未单独登记、已过时或一次性的历史文档，仅作证据留存，**不作为当前规则、计划或指令来源**。
> 当前规则见 [AGENTS.md](../../AGENTS.md) 与 [docs/agent/rules/README.md](../agent/rules/README.md)；当前计划索引见 [docs/plans/README.md](../plans/README.md)。

## 约定

- 新归档一律用 `git mv` 保留历史，并在下方索引登记；不要直接删除。
- 归档对象：未被 `docs/upstream-customizations.yaml` 单独登记的执行计划/设计稿、一次性核实报告与进度记录。
- 已单独登记、受 `check-upstream` 锚点保护的历史文档留在原位，只加归档横幅（见文末）。
- 恢复某份文档：`git mv` 回原目录，确认相对链接与 `make check-upstream`，必要时在 yaml 登记。

## 已归档：superpowers 计划与设计

### plans（51）

- [Node Colors, Project Header, and Fixed Workspace Preferences Implementation Plan](superpowers/plans/2026-08-21-node-colors-project-header-workspace-preferences.md)
- [视觉深度统一 Implementation Plan](superpowers/plans/2026-08-21-visual-consistency-unify.md)
- [会话锁定与可拖动浮动会话面板 Implementation Plan](superpowers/plans/2026-08-22-session-lock-and-draggable-chat-sheet.md)
- [Kanban-First Agent Workflows Implementation Plan](superpowers/plans/2026-11-09-kanban-agent-workflows.md)
- [Agent-first 工作流管理 Implementation Plan](superpowers/plans/2026-11-10-kanban-agent-first-workflow-management.md)
- [子会话/主会话事件隔离（WP-00）Implementation Plan](superpowers/plans/2026-11-10-kanban-subagent-lane-isolation.md)
- [Workflow Runtime Executor Implementation Plan](superpowers/plans/2026-11-10-kanban-workflow-runtime-executor.md)
- [Kanban-First Agent Workflows — 分层执行路线图 Implementation Plan](superpowers/plans/2026-11-10-kanban-workflow-runtime-roadmap.md)
- [Workflow 多 worktree 生命周期接入 Implementation Plan](superpowers/plans/2026-11-10-kanban-workflow-worktree-lifecycle.md)
- [Agent-first 工作流作者体验与参考模式迁移 Implementation Plan](superpowers/plans/2026-11-11-kanban-agent-first-workflow-authoring.md)
- [对话式任务系统实施计划](superpowers/plans/2026-11-12-conversation-driven-task-implementation.md)
- [安卓后台回复提醒：常驻通知可点 + 近实时推送 · 实施计划](superpowers/plans/2026-11-18-android-background-push.md)
- [证据门 + 自动补做 实施计划](superpowers/plans/2026-11-20-evidence-gated-autonomous-completion.md)
- [Live Compact 通用内核 + Codex 适配器 实施计划](superpowers/plans/2026-11-20-live-compact-universal-fold-core.md)
- [项目身份跨节点唯一：同名 / 同路径项目不再互相顶替](superpowers/plans/2026-11-20-project-identity-across-nodes.md)
- [Router 主动监管 + 2026-11-20 复审五项修复](superpowers/plans/2026-11-20-router-supervision-and-review-fixes.md)
- [离线优先的本地控制面：执行计划](superpowers/plans/2026-11-21-offline-first-local-control-plane.md)
- [Live compact 收尾：压缩竞态 · 计费口径 · 校准护栏 · 诊断字段](superpowers/plans/2026-11-22-live-compact-compact-race-calibration-and-billing-metric.md)
- [Router 收尾可信化：每轮可读总结 · 任务级巡检 · 跟进会话](superpowers/plans/2026-11-22-router-turn-settlement-supervision-and-session-follow.md)
- [边控端（Edge Controller）：握手 · 安装包 · 自更新](superpowers/plans/2026-11-23-edge-controller-handshake-and-installer.md)
- [Router 巡检回合可决策化 · 提问卡收口 · OOB 活跃判定 · 摘要保留决策](superpowers/plans/2026-11-23-router-oob-liveness-question-settle-and-summary.md)
- [Router 回合可信化第三轮：巡检回话 · OOB 恢复 · 摘要与失败判定 · 块流读取](superpowers/plans/2026-11-23-router-turn-trust-third-round.md)
- [移动端工作流两级弹层避让](superpowers/plans/2026-11-24-workflow-selector-mobile-placement.md)
- [Hermes 会话：回合边界后的续跑落盘 · 卡住回合的空闲看门狗](superpowers/plans/2026-11-25-hermes-turn-tail-and-turn-hang.md)
- [任务卡补齐 Router 提问标记与分级提醒](superpowers/plans/2026-11-25-task-card-router-marks.md)
- [会话展示一致性：活跃子会话可见 · 状态不跳变 · 尾部统计与思考块去重](superpowers/plans/2026-11-27-session-display-consistency.md)
- [Router 消息与推进 Implementation Plan](superpowers/plans/2026-11-28-router-message-and-advancement.md)
- [会话尾部重构：轮次控件行只在完整结束后出现 · 模型/上下文/缓存常驻状态条](superpowers/plans/2026-11-28-session-tail-controls-and-status-bar.md)
- [会话标题栏 Worktree / 工作区控制](superpowers/plans/2026-11-29-session-worktree-control.md)
- [edge 端 relay / direct 两路径重复渲染 project 组（2026-11-30）](superpowers/plans/2026-11-30-edge-relay-direct-dedup.md)
- [节点管理页信息层级与按钮一致性改造](superpowers/plans/2026-11-30-node-manager-ui.md)
- [节点管理页角色与 relay 身份修复](superpowers/plans/2026-11-30-node-role-relay-fix.md)
- [Router A–D 剩余工作代理拆分计划](superpowers/plans/2026-11-30-router-a-d-subagent-execution.md)
- [主控面板远程把 worker 切换为 controller](superpowers/plans/2026-11-30-ui-promote-worker.md)
- [移动端设置安全区、Agent 配置合并与节点页身份修正](superpowers/plans/2026-12-02-mobile-settings-agent-node-identity.md)
- [移动端设置页与 Agent 配置排版修复](superpowers/plans/2026-12-03-mobile-ui-polish.md)
- [运行视图收口：节点级执行图 · 安静默认 · 完成判定简化](superpowers/plans/2026-12-03-run-view-quiet-and-completion.md)
- [活动流一致性：回复展示稳定、排序统一、结算与体检修正](superpowers/plans/2026-12-04-activity-stream-consistency.md)
- [答复停住节点：目标解析与幂等收口](superpowers/plans/2026-12-06-answer-waiting-node-target.md)
- [Router 回合与空闲清扫的关闭竞态](superpowers/plans/2026-12-06-router-turn-close-race.md)
- [传送可靠性：agent loop 中途注入、显式未送达与水位兜底](superpowers/plans/2026-12-08-delivery-reliability.md)
- [重启恢复写入证据与证据门的显式声明](superpowers/plans/2026-12-08-restart-write-evidence.md)
- [取消回合的收口兜底：interrupt 已 ACK 但无 result 时强制收口](superpowers/plans/2026-12-10-cancel-stalled-turn-watchdog.md)
- [回合边界的内容判据：非人类来源 result 按收尾正文收口](superpowers/plans/2026-12-10-result-boundary-by-content.md)
- [模型来源链：重试/答复从当前 Run 图取模型，历次尝试不可变](superpowers/plans/2026-12-11-model-source-chain.md)
- [Router / 取消路径完整性修复](superpowers/plans/2026-12-11-route-integrity-fixes.md)
- [停止按钮覆盖 CLI 自发代次（后台流回合）](superpowers/plans/2026-12-12-cancel-background-generation.md)
- [Task 面板统一入口（CLI 委托）](superpowers/plans/2026-12-12-task-panel-unified-cli-entry.md)
- [Workflow Task Creation Unification Implementation Plan](superpowers/plans/2026-12-12-workflow-task-creation-unification.md)
- [Workflow/Router 自由度改造 — 监督门槛 / 并行默认 / 发布审批残留](superpowers/plans/2026-12-14-router-freedom-reform.md)
- [Workflow / Router 自由度改造计划](superpowers/plans/2026-12-14-workflow-router-freedom.md)

### specs（13）

- [Node colors, project header, and fixed workspace preferences design](superpowers/specs/2026-08-21-node-colors-and-project-header-design.md)
- [会话锁定与可拖动浮动会话面板设计](superpowers/specs/2026-08-22-session-lock-and-draggable-chat-sheet-design.md)
- [MindFS 看板优先的 Agent 工作流架构设计](superpowers/specs/2026-11-09-kanban-first-agent-workflows-design.md)
- [对话式任务系统设计](superpowers/specs/2026-11-12-conversation-driven-task-design.md)
- [安卓后台回复提醒：常驻通知可点 + 近实时推送](superpowers/specs/2026-11-18-android-background-push-design.md)
- [MindFS 原生上下文活压缩（Live Compact）设计](superpowers/specs/2026-11-18-mindfs-native-live-compact-design.md)
- [Live Compact B3-A 评估与设计：文本块卡片](superpowers/specs/2026-11-20-live-compact-b3-text-cards-design.md)
- [Live Compact 折叠择时、计量口径与前缀安全 · 设计（2026-11-20）](superpowers/specs/2026-11-20-live-compact-fold-timing-and-accounting-design.md)
- [Live Compact 通用内核 + Harness 适配器 · 设计（2026-11-20）](superpowers/specs/2026-11-20-live-compact-universal-fold-core-design.md)
- [飞书通道与外部入口设计](superpowers/specs/2026-11-21-feishu-channel-and-intake-design.md)
- [离线优先的本地控制面（Edge Control Replica）设计](superpowers/specs/2026-11-21-offline-first-local-control-plane-design.md)
- [Router 负责人化与 Raven / AionUi 吸收计划收敛稿](superpowers/specs/2026-11-28-router-raven-aionui-convergence.md)
- [Router 任务负责人化设计](superpowers/specs/2026-11-28-router-task-owner-design.md)

## 已登记、保留原位的历史文档

- [PROGRESS.md](../../PROGRESS.md) — 2026-12-14 回合收口修复进度记录（G-ZF）。
- [HANDOFF_ANALYSIS.md](../../HANDOFF_ANALYSIS.md) — 2026-12-15 handoff 核实报告（G-ZP）。
- [HANDOFF_ANALYSIS_2.md](../../HANDOFF_ANALYSIS_2.md) — 同基线完整版核实报告（G-ZP）。
