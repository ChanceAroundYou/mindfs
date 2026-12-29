import { WorktreeIcon } from "../common/WorktreeIcon";
import { worktreePillStyle } from "./taskStyles";
import React from "react";
import { useI18n } from "../../i18n/index";
import { panelButtonStyle, panelInputStyle, panelSurfaceStyle } from "../shell/PanelShell";
import {
  LOOP_DEFAULT,
  LOOP_MAX,
  LOOP_MIN,
  setWorkflowNodeStartsNewSession,
  workflowNodeStartsNewSession,
  setWorkflowNodeUsesOwnWorktree,
  workflowNodeUsesOwnWorktree,
  setWorkflowNodeUsesPlanMode,
  workflowNodeUsesPlanMode,
  type WorkflowNodeDef,
} from "../../shared/workflowModel";
import { AgentSelector } from "../agent/AgentSelector";
import type { AgentStatus } from "../../shared/agentTypes";
import { WorkflowNodeIcon, CloseIcon, LoopNodeIcon, PlanModeIcon, NewSessionIcon } from "./WorkflowNodeIcons";
import { inspectorFrame, type InspectorLayout } from "./workflowEditorLayout";

// 节点属性浮动窗口。从 WorkflowCanvas 拆出来只为守住 500 行硬线，
// 行为与拆前一致：位置由父层算好（画布点击处附近），点外部/Esc 关闭由父层管。

/**
 * 面板里的布尔开关：图标 + 两个字的短标签，勾选态用主色，完整说明挂在 title
 * （hover 提示）。用 aria-pressed 而不是 checkbox —— 视觉上是开关按钮，
 * 读屏仍然报「按下/未按下」，并且读的是完整名称（short 只是版面缩写）。
 */
function NodeToggle({ testId, active, label, short, hint, icon, onToggle }: {
  testId: string;
  active: boolean;
  label: string;
  short?: string;
  hint: string;
  icon: React.ReactNode;
  onToggle: () => void;
}) {
  return (
    <button
      type="button"
      data-testid={testId}
      aria-pressed={active}
      aria-label={label}
      title={hint ? `${label} — ${hint}` : label}
      onClick={onToggle}
      style={{
        ...panelButtonStyle(active ? "primary" : "secondary"),
        ...(!short && worktreePillStyle(active ? "enabled" : "none")),
        minWidth: 0,
        height: 28,
        padding: "0 4px",
        display: "inline-flex",
        alignItems: "center",
        justifyContent: "center",
        gap: 3,
      }}
    >
      {icon}
      {short && <span style={{ fontSize: 11, fontWeight: 600, lineHeight: 1 }}>{short}</span>}
    </button>
  );
}

export type WorkflowNodeInspectorProps = {
  node: WorkflowNodeDef;
  position: { x: number; y: number };
  /** anchored：贴着节点（桌面）；sheet：贴底的抽屉（手机，忽略 position）。 */
  layout?: InspectorLayout;
  inspectorRef: React.Ref<HTMLDivElement>;
  labels: Record<string, string>;
  dirty: boolean;
  agents: AgentStatus[];
  onClose: () => void;
  onPatch: (patch: Partial<WorkflowNodeDef>) => void;
  onOpenLoop: () => void;
  /** run 模式：冻结节点（已触发）→ 只读视图，不渲染任何可编辑字段。 */
  locked?: boolean;
};

export function WorkflowNodeInspector({
  node: selected,
  position,
  layout = "anchored",
  inspectorRef,
  labels,
  dirty,
  agents,
  onClose,
  onPatch: patchSelected,
  onOpenLoop,
  locked,
}: WorkflowNodeInspectorProps) {
  const { t } = useI18n();

  // 冻结节点的只读卡片：只报节点类型与「只读」提示。不渲染编辑字段，
  // 也就不存在「改了但不该保存」的路径；草稿模式的字段与测试钉住的 testid 不受影响。
  if (locked) {
    return (
      <div
        ref={inspectorRef}
        data-testid="workflow-canvas-inspector"
        data-layout={layout}
        data-frozen="true"
        style={{
          position: "fixed",
          ...inspectorFrame(layout, position),
          zIndex: 1000,
          ...panelSurfaceStyle(),
          display: "flex",
          flexDirection: "column",
          gap: "8px",
          fontSize: "12px",
          boxShadow: "0 8px 24px rgba(0, 0, 0, 0.2)",
          border: "2px solid var(--accent-color, #3b82f6)",
          padding: "10px",
        }}
      >
        <div style={{ display: "flex", gap: "6px", alignItems: "center" }}>
          <WorkflowNodeIcon kind={selected.kind} size={18} />
          <span style={{ fontWeight: 600, color: "var(--accent-color)" }}>{labels[selected.kind] || selected.kind}</span>
        </div>
        <div style={{ opacity: 0.75 }}>{t("task.workflowCanvas.readOnlyHint")}</div>
        <button
          type="button"
          onClick={onClose}
          style={{ ...panelButtonStyle("secondary"), padding: "4px 10px", minWidth: "unset", fontSize: "14px", display: "flex", alignItems: "center", alignSelf: "flex-end" }}
          title="关闭 (Esc)"
        >
          <CloseIcon size={14} />
        </button>
      </div>
    );
  }

  return (
    <div
      ref={inspectorRef}
      data-testid="workflow-canvas-inspector"
      data-layout={layout}
      style={{
        position: "fixed",
        ...inspectorFrame(layout, position),
        zIndex: 1000,
        overflowY: "auto",
        ...panelSurfaceStyle(),
        display: "flex",
        flexDirection: "column",
        gap: "8px",
        fontSize: "12px",
        boxShadow: "0 8px 24px rgba(0, 0, 0, 0.2)",
        border: "2px solid var(--accent-color, #3b82f6)",
      }}
    >
      {/* 标题栏 */}
      <div style={{ display: "flex", gap: "8px", alignItems: "center", justifyContent: "space-between", borderBottom: "1px solid var(--border-color)", paddingBottom: "8px" }}>
        <div style={{ display: "flex", gap: "6px", alignItems: "center", flex: 1 }}>
          <WorkflowNodeIcon kind={selected.kind} size={18} />
          <span style={{ fontWeight: 600, color: "var(--accent-color)" }}>
            {labels[selected.kind] || selected.kind}
          </span>
          {dirty ? (
            <span title={t("task.workflowCanvas.unsaved")} style={{ fontSize: "10px", color: "var(--warning-color, #f59e0b)" }}>
              ● 未保存
            </span>
          ) : null}
        </div>
        {/* Agent 选择就是一个图标：放右上角，不再占一整块「Agent 配置」区域
            （用户 2026-11-20：「agent 配置用 agentselector 图标就够了，放到右上角去」）。
            点开是同一个菜单，选完直接写回 params.agent/model。 */}
        {selected.kind === "agent" && agents.length > 0 ? (
          <AgentSelector
            agent={String(selected.params?.agent ?? "claude")}
            model={String(selected.params?.model ?? "")}
            mode=""
            effort=""
            fastService=""
            agents={agents}
            compact
            allowDefaultModel
            onAgentChange={(agent, model) => {
              const updates: Record<string, any> = { agent };
              // 选择器用空串表示「默认模型」；写回时必须落成显式哨兵，
              // 否则空值会被执行层读成「继承 workflow 默认模型」。
              updates.model = model || "default";
              patchSelected({ params: { ...selected.params, ...updates } });
            }}
            onModeChange={() => {}}
            onEffortChange={() => {}}
            onFastServiceChange={() => {}}
            onLongContextChange={() => {}}
          />
        ) : null}
        <button
          type="button"
          onClick={onClose}
          style={{
            ...panelButtonStyle("secondary"),
            padding: "4px 10px",
            minWidth: "unset",
            fontSize: "14px",
            display: "flex",
            alignItems: "center",
          }}
          title="关闭 (Esc)"
        >
          <CloseIcon size={14} />
        </button>
      </div>

      {/* 节点名称 */}
      <div style={{ display: "flex", gap: "6px", alignItems: "center" }}>
        <span style={{ minWidth: "50px" }}>{t("task.workflowCanvas.name")}</span>
        <input
          value={selected.name || ""}
          onChange={(e) => patchSelected({ name: e.target.value })}
          placeholder="节点名称"
          style={{ ...panelInputStyle(), flex: 1 }}
        />
      </div>
      {selected.kind === "agent" ? (
        <>
          {/* 没有 agent 清单（旧后端 / 探测未完成）时退回手填，至少还能改。 */}
          {agents.length === 0 ? (
            <div style={{ display: "flex", gap: "6px", alignItems: "center" }}>
              <span>{t("task.workflowCanvas.agent")}</span>
              <input
                value={String(selected.params?.agent ?? "")}
                onChange={(e) => patchSelected({ params: { ...selected.params, agent: e.target.value } })}
                style={{ ...panelInputStyle(), flex: 1 }}
              />
              <span>{t("task.workflowCanvas.model")}</span>
              <input
                value={String(selected.params?.model ?? "")}
                onChange={(e) => patchSelected({ params: { ...selected.params, model: e.target.value } })}
                style={{ ...panelInputStyle(), flex: 1 }}
              />
            </div>
          ) : null}

          {/* Prompt 输入 */}
          <div style={{ display: "flex", gap: "6px", alignItems: "flex-start", flexDirection: "column" }}>
            <div style={{ display: "flex", alignItems: "center", gap: "6px", width: "100%" }}>
              <span style={{ fontWeight: 600 }}>{t("task.prompt")}</span>
              <span style={{ fontSize: "10px", color: "var(--text-secondary)", flex: 1 }}>
                {t("task.promptInfo")}
              </span>
            </div>
            <textarea
              value={String(selected.params?.prompt ?? "")}
              onChange={(e) => patchSelected({ params: { ...selected.params, prompt: e.target.value } })}
              placeholder="输入任务提示词..."
              rows={6}
              style={{ ...panelInputStyle(), width: "100%", resize: "vertical", lineHeight: 1.5, fontFamily: "monospace" }}
            />
          </div>

          {/* 三个布尔开关收成一行等宽的「图标 + 短标签」按钮：勾选态用主色，
              完整说明走 hover 提示（title）。Plan 就是原来那个「写入」开关的
              反面 —— 开 Plan 就不写工作区，取消就写（用户 2026-11-20 裁定）。 */}
          <div data-testid="workflow-node-toggles" style={{ display: "grid", gridTemplateColumns: "repeat(3, minmax(0, 1fr))", gap: "4px" }}>
            <NodeToggle
              testId="workflow-node-plan-mode"
              active={workflowNodeUsesPlanMode(selected)}
              label={t("task.workflowCanvas.planMode")}
              short={t("task.workflowCanvas.planModeShort")}
              hint={t("task.workflowCanvas.planModeHint")}
              icon={<PlanModeIcon size={14} />}
              onToggle={() => patchSelected({ params: setWorkflowNodeUsesPlanMode(selected.params, !workflowNodeUsesPlanMode(selected)) })}
            />
            <NodeToggle
              testId="workflow-node-new-session"
              active={workflowNodeStartsNewSession(selected)}
              label={t("task.workflowCanvas.newSessionPerNode")}
              short={t("task.workflowCanvas.newSessionPerNodeShort")}
              hint={t("task.workflowCanvas.newSessionPerNodeHint")}
              icon={<NewSessionIcon size={14} />}
              onToggle={() => patchSelected({ params: setWorkflowNodeStartsNewSession(selected.params, !workflowNodeStartsNewSession(selected)) })}
            />
            <NodeToggle
              testId="workflow-node-independent-worktree"
              active={workflowNodeUsesOwnWorktree(selected)}
              label={t("task.workflowCanvas.independentWorktree")}
              hint={t("task.workflowCanvas.independentWorktreeHint")}
              icon={<WorktreeIcon size={16} state={workflowNodeUsesOwnWorktree(selected) ? "enabled" : "none"} />}
              onToggle={() => patchSelected({ params: setWorkflowNodeUsesOwnWorktree(selected.params, !workflowNodeUsesOwnWorktree(selected)) })}
            />
          </div>
        </>
      ) : null}
      {selected.kind === "loop" ? (
        <>
          <div style={{ padding: "8px", background: "var(--button-bg)", borderRadius: "4px" }}>
            <div style={{ fontSize: "11px", fontWeight: 600, color: "var(--text-secondary)", marginBottom: "8px" }}>循环配置</div>
            <label style={{ display: "flex", gap: "6px", alignItems: "center", marginBottom: "8px" }}>
              <span style={{ minWidth: "80px" }}>{t("task.workflowCanvas.maxIterations")}</span>
              <input
                type="number"
                min={LOOP_MIN}
                max={LOOP_MAX}
                value={Number(selected.params?.max_iterations ?? LOOP_DEFAULT)}
                onChange={(e) => patchSelected({ params: { ...selected.params, max_iterations: Number(e.target.value) } })}
                style={{ ...panelInputStyle(), width: "80px" }}
              />
              <span style={{ fontSize: "10px", color: "var(--text-secondary)" }}>({LOOP_MIN}-{LOOP_MAX})</span>
            </label>
            <label style={{ display: "flex", gap: "6px", flexDirection: "column", alignItems: "stretch" }}>
              <span style={{ fontWeight: 600 }}>{t("task.workflowCanvas.exitExpression")}</span>
              <input
                data-testid="workflow-loop-exit"
                value={String(selected.params?.exit_expression ?? "")}
                placeholder={t("task.workflowCanvas.exitPlaceholder")}
                onChange={(e) => patchSelected({ params: { ...selected.params, exit_expression: e.target.value } })}
                style={{ ...panelInputStyle() }}
              />
              <div style={{ fontSize: "10px", color: "var(--text-secondary)", lineHeight: 1.4 }}>{t("task.workflowCanvas.exitHint")}</div>
            </label>
          </div>
          <button
            type="button"
            data-testid="workflow-loop-enter"
            onClick={onOpenLoop}
            style={{ ...panelButtonStyle("primary"), alignSelf: "stretch", display: "flex", alignItems: "center", justifyContent: "center", gap: "6px" }}
          >
            <LoopNodeIcon size={16} />
            {t("task.workflowCanvas.editInnerGraph")}
          </button>
        </>
      ) : null}
      {selected.kind === "condition" ? (
        <div style={{ padding: "8px", background: "var(--button-bg)", borderRadius: "4px" }}>
          <div style={{ fontSize: "11px", fontWeight: 600, color: "var(--text-secondary)", marginBottom: "8px" }}>条件分支</div>
          <label style={{ display: "flex", gap: "6px", flexDirection: "column", alignItems: "stretch", marginBottom: "8px" }}>
            <span>{t("task.workflowCanvas.conditionExpression")}</span>
            <input
              data-testid="workflow-condition-expression"
              value={String(selected.params?.expression ?? "")}
              onChange={(e) => patchSelected({ params: { ...selected.params, expression: e.target.value } })}
              placeholder={t("task.workflowCanvas.conditionExpressionHint")}
              style={{ ...panelInputStyle() }}
            />
            <div style={{ fontSize: "10px", color: "var(--text-secondary)" }}>{t("task.workflowCanvas.conditionExpressionHint")}</div>
          </label>
          <label style={{ display: "flex", gap: "6px", flexDirection: "column", alignItems: "stretch" }}>
            <span>{t("task.workflowCanvas.routes")}</span>
            <input
              value={((selected.params?.routes as string[] | undefined) ?? []).join(",")}
              onChange={(e) =>
                patchSelected({
                  params: { ...selected.params, routes: e.target.value.split(",").map((s) => s.trim()).filter(Boolean) },
                })
              }
              placeholder="pass, fail"
              style={{ ...panelInputStyle() }}
            />
            <div style={{ fontSize: "10px", color: "var(--text-secondary)" }}>用逗号分隔多个分支</div>
          </label>
        </div>
      ) : null}
      {selected.kind === "human_gate" ? (
        <div style={{ padding: "8px", background: "var(--button-bg)", borderRadius: "4px" }}>
          <div style={{ fontSize: "11px", fontWeight: 600, color: "var(--text-secondary)", marginBottom: "8px" }}>{t("task.workflowCanvas.gatePrompt")}</div>
          <textarea
            data-testid="workflow-gate-prompt"
            value={String(selected.params?.prompt ?? "")}
            onChange={(e) => patchSelected({ params: { ...selected.params, prompt: e.target.value } })}
            rows={4}
            style={{ ...panelInputStyle(), width: "100%", resize: "vertical", lineHeight: 1.5 }}
          />
        </div>
      ) : null}
      {selected.kind === "notify" ? (
        <div style={{ padding: "8px", background: "var(--button-bg)", borderRadius: "4px" }}>
          <div style={{ fontSize: "11px", fontWeight: 600, color: "var(--text-secondary)", marginBottom: "8px" }}>{t("task.workflowCanvas.notifyMessage")}</div>
          <textarea
            data-testid="workflow-notify-message"
            value={String(selected.params?.message ?? "")}
            onChange={(e) => patchSelected({ params: { ...selected.params, message: e.target.value } })}
            rows={4}
            style={{ ...panelInputStyle(), width: "100%", resize: "vertical", lineHeight: 1.5 }}
          />
        </div>
      ) : null}
    </div>
  );
}