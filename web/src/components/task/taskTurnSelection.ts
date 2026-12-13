import type { AgentStatus } from "../../shared/agentTypes";
import { with1MSuffix } from "../../shared/modelName";
import {
  getAgentDefaults,
  resolveEffortOnSwitch,
  resolveLongContextOnSwitch,
  strip1MSuffix,
} from "../action/modelUtils";

/** 两处任务入口共用的一份“本轮选择”；空值表示沿用 Agent / Router 默认。 */
export type TaskTurnChoice = {
  agent?: string;
  model?: string;
  effort?: string;
  longContext?: boolean;
  fastService?: "" | "on" | "off";
  mode?: string;
};

export function switchTaskAgent<T extends TaskTurnChoice>(
  prev: T,
  nextAgent: string,
  nextModel: string | undefined,
  agents: AgentStatus[] = [],
): T {
  const nextStatus = agents.find((item) => item.name === nextAgent);
  const defaults = getAgentDefaults(nextStatus);
  const explicitModel = String(nextModel || "").trim();
  const modelBase = explicitModel || strip1MSuffix(defaults.model || "");
  const agentChanged = nextAgent !== (prev.agent || "");
  const modelInfo = nextStatus?.models?.find(
    (item) => strip1MSuffix(item.id) === strip1MSuffix(modelBase),
  );
  const availableEfforts = modelInfo?.efforts?.length ? modelInfo.efforts : nextStatus?.efforts || [];
  const nextLongContext = resolveLongContextOnSwitch({
    nextAgent,
    nextModel: modelBase,
    prevLongContext: !!prev.longContext,
  });
  return {
    ...prev,
    agent: nextAgent,
    model: nextLongContext ? with1MSuffix(modelBase, true) : strip1MSuffix(modelBase),
    longContext: nextLongContext,
    effort: resolveEffortOnSwitch({
      nextAgent,
      nextModel: modelBase,
      prevEffort: agentChanged ? "" : (prev.effort || ""),
      defaultEffort: defaults.effort || "",
      availableEfforts,
    }),
    fastService: agentChanged ? defaults.fastService : prev.fastService,
    mode: agentChanged ? "" : prev.mode,
  };
}

export function toggleTaskLongContext<T extends TaskTurnChoice>(
  prev: T,
  next: boolean,
  agents: AgentStatus[] = [],
): T {
  const agentName = prev.agent || "claude";
  const status = agents.find((item) => item.name === agentName);
  const base = prev.model || getAgentDefaults(status).model || "";
  return { ...prev, longContext: next, model: base ? with1MSuffix(base, next) : prev.model };
}