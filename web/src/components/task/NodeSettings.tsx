import { ChevronIcon } from "../common/ChevronIcon";
import React, { createContext, useContext, useState } from "react";
import type { AgentStatus } from "../../shared/agentTypes";
import type { WorkflowGraph } from "../../shared/workflowModel";
import { useI18n } from "../../i18n";
import { AgentSelector } from "../agent/AgentSelector";

import { editKeyAction, EditActions, editorStyle } from "../common/InlineEditor";
import { pencilStyle } from "./taskDetailStyles";
import { PencilIcon } from "../action/composerIcons";
import type { SessionPresentationSummary } from "../../shared/sessionPresentationTypes";

export const RunSessionsContext = createContext<Record<string, SessionPresentationSummary>>({});
type Patch = { prompt: string } | { agent: string; model: string };
type Settings = {
  agents: AgentStatus[];
  graph?: WorkflowGraph;
  readTail?: (key: string) => Promise<{ text: string; updated?: string; name?: string }>;
  previews?: () => Promise<Record<string, { name: string; text: string; updated_at: string }>>;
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
  const [expanded, setExpanded] = useState(false);
  const [draft, setDraft] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const cancel = () => { setDraft(null); setError(""); };
  const saveDraft = () => {
    if (draft !== null && draft !== prompt && !busy) void apply({ prompt: draft });
  };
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
  const body: React.CSSProperties = {
    ...editorStyle, display: "block", width: "100%", fontWeight: 400, lineHeight: 1.6,
    padding: "6px 8px", whiteSpace: "pre-wrap", overflowWrap: "anywhere", maxHeight: 240, overflow: "auto",
  };
  return <>
    <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
      {heading}
      {editable && agents.length ? (
        <div style={{ marginLeft: "auto", maxWidth: "55%" }}>
          <AgentSelector showModelLabel compact showChevron agents={agents} agent={selected || agents[0].name}
            model={chosen === "default" ? "" : chosen} allowDefaultModel viewportMenu
            onAgentChange={(agent, model) => void apply({ agent, model: model || "default" })} />
        </div>
      ) : <span style={{ fontSize: 12 }}>{[selected, chosen].filter(Boolean).join(" · ")}</span>}
    </div>
    {children}
    {node?.kind === "agent" && (
      <details onToggle={event => setExpanded(event.currentTarget.open)} style={{ fontSize: 13, borderTop: "1px solid var(--border-color)" }}>
        <summary className="mindfs-disclosure" style={{ display: "flex", alignItems: "center", cursor: "pointer", minHeight: 34, paddingRight: 10, gap: 6 }}>
          <span style={{ color: "var(--accent-color)" }}>{t("task.prompt")}</span>
          {expanded && editable && <span onClick={e => e.preventDefault()}>
            {draft === null ? <button type="button" style={pencilStyle(busy)} aria-label={t("common.edit")}
              disabled={busy} onClick={() => setDraft(prompt)}><PencilIcon /></button> :
              <EditActions busy={busy} disabled={draft === prompt} onSave={saveDraft} onCancel={cancel} />}
          </span>}
          <span style={{ flex: 1 }} />
          <ChevronIcon open={expanded} />
        </summary>
        {draft === null ? <div style={{ ...body, borderColor: "transparent" }}>{prompt}</div> :
          <textarea autoFocus aria-label={t("task.prompt")} rows={6} value={draft} disabled={busy}
            style={{ ...body, resize: "none", outline: "none",
              boxShadow: "0 0 0 1px color-mix(in srgb, var(--accent-color) 18%, transparent)" }} onChange={e => setDraft(e.target.value)}
            onKeyDown={e => {
              e.stopPropagation();
              const action = editKeyAction(e.nativeEvent, true);
              if (!action) return;
              e.preventDefault();
              if (action === "cancel") cancel();
              else saveDraft();
            }} />}
      </details>
    )}
    {error && <div role="alert">{error}</div>}
  </>;
}
