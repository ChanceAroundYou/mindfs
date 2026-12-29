import { useRef, useState } from "react";
import { useI18n } from "../../i18n";
import { fetchAgents, type AgentStatus } from "../../services/agents";
import { reportError } from "../../services/net/error";
import { updateAgentDefaultModel } from "../../services/prefs/preferences";
import { getAgentDefaults } from "./modelUtils";

type Selection = {
  draftKey: string;
  agent: string;
  model: string;
  saved: Promise<string | null>;
};

// 普通会话显式点选才写全局偏好。恢复默认时，服务端会在收到消息时读取该偏好，
// 因此紧接着的发送必须等清除写入完成。具体型号的消息仍可直接发送。
export function useAgentModelPreference(
  nodeId: string | undefined,
  draftKey: string,
  selectedAgent: string,
  selectedModel: string,
  setModel: (model: string) => void,
  setAgents: (agents: AgentStatus[]) => void,
) {
  const { t } = useI18n();
  const [pending, setPending] = useState<Selection>();
  const tail = useRef<Promise<string | null> | undefined>(undefined);
  const current = useRef({ nodeId, draftKey, selectedAgent });
  current.current = { nodeId, draftKey, selectedAgent };

  function handleExplicitModelSelect(agent: string, nextModel: string) {
    const model = nextModel.trim() === "default" ? "" : nextModel.trim();
    // 快速连点按选择顺序写入，旧响应不能覆盖新选择或其它节点的目录。
    const saved: Selection["saved"] = Promise.resolve(tail.current).then(async () => {
      try {
        await updateAgentDefaultModel(agent, model);
        const agents = await fetchAgents(true, nodeId);
        if (tail.current !== saved) return null;
        if (current.current.nodeId === nodeId) setAgents(agents);
        return getAgentDefaults(agents.find(item => item.name === agent)).model;
      } catch {
        if (tail.current === saved) {
          if (!model && current.current.draftKey === draftKey && current.current.selectedAgent === agent) {
            setModel(agent === selectedAgent ? selectedModel : "");
          }
          reportError("file.write_failed", t("agentConfig.customModelSaveFailed"));
        }
        return null;
      } finally {
        if (tail.current === saved) {
          tail.current = undefined;
          setPending(undefined);
        }
      }
    });
    tail.current = saved;
    setPending({ draftKey, agent, model, saved });
  }

  const active = pending?.draftKey === draftKey && pending.agent === selectedAgent;
  return { handleExplicitModelSelect, pending: active ? pending : undefined };
}
