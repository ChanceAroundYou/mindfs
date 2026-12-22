import React, { createContext, useContext, useState } from "react";
import type { AgentStatus } from "../../shared/agentTypes";
import type { WorkflowGraph } from "../../shared/workflowModel";
import { useI18n } from "../../i18n";
import { AgentSelector } from "../agent/AgentSelector";

import { panelButtonStyle } from "../shell/PanelShell";
import { pencilStyle } from "./taskDetailStyles";
import { PencilIcon } from "../action/composerIcons";
import type { SessionPresentationSummary } from "../../shared/sessionPresentationTypes";

export const RunSessionsContext = createContext<Record<string, SessionPresentationSummary>>({});
type Patch = { prompt: string } | { agent: string; model: string };
type Settings = {
  agents: AgentStatus[];
  graph?: WorkflowGraph;
  save?: (node: string, patch: Patch) => Promise<void>;
};
export const NodeSettingsContext = createContext<Settings>({ agents: [] });

export function NodeSettings({ id, agent, model, heading, children }: React.PropsWithChildren<{
  heading: React.ReactNode; id: string; agent?: string; model?: string;
}>) {
  const { agents, graph, save } = useContext(NodeSettingsContext);
  const { t } = useI18n();
  const node = graph?.nodes.find(n => n.id === id);
  const editable = node?.kind === "agent" && save;
  const params = node?.params;
  const prompt = String(params?.prompt ?? "");
  const [draft, setDraft] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const selected = params?.agent && params.agent !== "auto" ? String(params.agent) : agent;
  const chosen = String(params?.model || model || "");
  async function apply(patch: Patch) {
    if (!editable || busy) return;
    setBusy(true);
    setError("");
    try {
      await editable(id, patch);
      if ("prompt" in patch) setDraft(null);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }
  return <>
    <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
      {heading}
      {editable && agents.length ? (
        <div style={{ marginLeft: "auto", maxWidth: "55%" }}>
          <AgentSelector showModelLabel compact showChevron agents={agents} agent={selected || agents[0].name}
          model={chosen === "default" ? "" : chosen} allowDefaultModel viewportMenu
          onAgentChange={(agent, model) => void apply({ agent, model: model || "default" })} />
        </div>
      ) : <span style={{ fontSize: 11 }}>{[selected, chosen].filter(Boolean).join(" · ")}</span>}
    </div>
    {children}
    {node?.kind === "agent" && (
      <details style={{ fontSize: 12, borderTop: "1px solid var(--border-color)" }}>
        <summary style={{ cursor: "pointer", paddingTop: 8, paddingBottom: 3 }}>{t("task.prompt")}</summary>
        {draft === null ? <>
          <div style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere", maxHeight: 220, overflow: "auto" }}>{prompt}</div>
          {editable && <button type="button" style={pencilStyle(busy)} aria-label={t("common.edit")} disabled={busy} onClick={() => setDraft(prompt)}><PencilIcon /></button>}
        </> : <>
          <textarea aria-label={t("task.prompt")} rows={6} value={draft} disabled={busy}
            style={{ width: "100%", boxSizing: "border-box", color: "inherit", background: "transparent" }}
            onChange={e => setDraft(e.target.value)} />
          <button type="button" style={panelButtonStyle("primary")} disabled={busy || draft === prompt} onClick={() => void apply({ prompt: draft })}>{t("common.save")}</button>
          <button type="button" style={panelButtonStyle("secondary")} disabled={busy} onClick={() => { setDraft(null); setError(""); }}>{t("common.cancel")}</button>
        </>}
      </details>
    )}
    {error && <div role="alert">{error}</div>}
  </>;
}
