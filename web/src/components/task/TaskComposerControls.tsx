import { useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import type { AgentStatus } from "../../shared/agentTypes";
import type { WorkflowChoice } from "../../shared/taskComments";
import { DEFAULT_TASK_AGENT } from "../../app/appTask";
import { AgentSelector } from "../agent/AgentSelector";
import { useI18n } from "../../i18n";
import { WorkflowSelector } from "./WorkflowSelector";

export function TaskComposerControls({ before, agents, agent, model, mode, effort, longContext, fastService, onAgentChange, onModeChange, onEffortChange, onLongContextChange, onFastServiceChange, choice, versionId, onWorkflowChange, menuPlacement }: {
  before?: ReactNode;
  agents?: AgentStatus[];
  agent?: string;
  model?: string;
  mode?: string;
  effort?: string;
  longContext?: boolean;
  fastService?: "" | "on" | "off";
  onAgentChange?: (agent: string, model?: string) => void;
  onModeChange?: (mode?: string) => void;
  onEffortChange?: (effort?: string) => void;
  onLongContextChange?: (enabled: boolean) => void;
  onFastServiceChange?: (value?: "" | "on" | "off") => void;
  choice: WorkflowChoice;
  versionId: string;
  onWorkflowChange: (choice: WorkflowChoice, versionId: string) => void;
  menuPlacement: "top" | "bottom";
}) {
  const { t } = useI18n();
  const [anchor, setAnchor] = useState<{ left: number; top: number } | null>(null);
  return <>
    {before}
    {agents && agents.length > 0 && onAgentChange ? <AgentSelector
      agent={agent || DEFAULT_TASK_AGENT} model={model} mode={mode} effort={effort} longContext={longContext} fastService={fastService}
      agents={agents} onAgentChange={onAgentChange} onModeChange={onModeChange} onEffortChange={onEffortChange}
      onLongContextChange={onLongContextChange} onFastServiceChange={onFastServiceChange}
      compact allowDefaultModel menuPlacement={menuPlacement} viewportMenu
    /> : null}
    <button type="button" data-testid="task-advanced-controls" aria-label={t("task.advanced")} title={t("task.advanced")}
      aria-expanded={!!anchor} onMouseDown={event => event.preventDefault()}
      onClick={event => { const rect = event.currentTarget.getBoundingClientRect(); setAnchor(anchor ? null : { left: rect.left, top: Math.max(0, rect.top - 34) }); }}
      style={{ display: "flex", alignItems: "center", justifyContent: "center", width: 28, height: 28, cursor: "pointer", color: "var(--text-secondary)", border: 0, background: "transparent" }}>
      <span aria-hidden="true">⋯{choice !== "empty" ? "•" : ""}</span>
    </button>
    {anchor && typeof document !== "undefined" && createPortal(
      <div style={{ position: "fixed", left: anchor.left, top: anchor.top, zIndex: 10000, background: "var(--menu-bg)", border: "1px solid var(--menu-border)", borderRadius: 8 }}>
        <WorkflowSelector choice={choice} versionId={versionId} onChange={onWorkflowChange} />
      </div>, document.body,
    )}
  </>;
}
