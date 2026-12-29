import type { ReactNode } from "react";
import type { AgentStatus } from "../../shared/agentTypes";
import type { WorkflowChoice } from "../../shared/taskComments";
import { DEFAULT_TASK_AGENT } from "../../app/appTask";
import { AgentSelector } from "../agent/AgentSelector";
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
  return <>
    {before}
    {agents && agents.length > 0 && onAgentChange ? <AgentSelector
      agent={agent || DEFAULT_TASK_AGENT} model={model} mode={mode} effort={effort} longContext={longContext} fastService={fastService}
      agents={agents} onAgentChange={onAgentChange} onModeChange={onModeChange} onEffortChange={onEffortChange}
      onLongContextChange={onLongContextChange} onFastServiceChange={onFastServiceChange}
      compact allowDefaultModel menuPlacement={menuPlacement} viewportMenu
    /> : null}
    <WorkflowSelector choice={choice} versionId={versionId} onChange={onWorkflowChange} />
  </>;
}
