import { ChevronIcon } from "../common/ChevronIcon";
import { NodeSessionMenu, sessionTime } from "./NodeSessionMenu";
import { confirmSessionChange } from "./useRunViewEntry";
import { NodeSettings, NodeSettingsContext, RunSessionsContext } from "./NodeSettings";
import React, { useContext, useState } from "react";
import { useI18n } from "../../i18n/index";
import type { MessageKey } from "../../i18n";
import type { NodeRunPayload, WorkflowNodeSessionOperation } from "../../shared/taskComments";
import { SessionTypeIcon } from "../common/SessionTypeIcon";
import {
  latestNodeRun,
  nodeSessionHistory,
  nodeSessionKeys,
  nodeSessionSplit,
  nodeShowsNotRunYet,
} from "./runGraphModel";
import { nodeRunStatusColor, nodeRunStatusLabel } from "./runTimelineModel";

const NODE_STATUS_HINT_KEYS: Record<string, MessageKey> = {
  unknown: "task.runView.hint.unknown",
  cancelled: "task.runView.hint.cancelled",
};

export type NodeDetailProps = {
  node: { id: string; name?: string };
  nodeLabel: (nodeID: string) => string;
  status: string;
  nodeRuns: NodeRunPayload[];
  nodeIDs: string[];
  onOpenSession?: (sessionKey: string) => void;
  onSessionOperation?: (
    operation: WorkflowNodeSessionOperation,
    sessionKey?: string,
    reason?: string,
  ) => Promise<void>;
  hideTitle?: boolean;
};

export function NodeDetail({
  node,
  nodeLabel,
  status,
  nodeRuns,
  onOpenSession,
  onSessionOperation,
  hideTitle = false,
}: NodeDetailProps) {
  const { t, locale } = useI18n();
  const [historyOpen, setHistoryOpen] = useState(false);
  const [menu, setMenu] = useState<"actions" | "sessions" | null>(null);
  const sessions = useContext(RunSessionsContext);
  const { graph, readTail } = useContext(NodeSettingsContext);
  const kind = graph?.nodes.find(n => n.id === node.id)?.kind;
  const [sessionBusy, setSessionBusy] = useState(false);
  const [sessionError, setSessionError] = useState("");
  const statusColor = nodeRunStatusColor(status);
  const statusHintKey = NODE_STATUS_HINT_KEYS[status];
  const runs = nodeRuns.filter((row) => row.graph_node_id === node.id);
  const { current, history } = nodeSessionSplit(nodeRuns, node.id);
  const [tail, setTail] = useState<{ key: string; text: string }>();
  const updated = current ? sessions[current]?.updated_at : undefined;
  React.useEffect(() => {
    if (!current || !readTail) return;
    let active = true;
    readTail(current).then(text => {
      if (active) setTail({ key: current, text });
    });
    return () => { active = false; };
  }, [current, updated, readTail]);
  const choices = new Map<string, { key: string; name: string; time?: string }>();
  if (menu === "sessions") {
    for (const id of new Set(nodeRuns.map(row => row.graph_node_id))) {
      for (const key of nodeSessionKeys(nodeRuns, id)) {
        if (key === current || choices.has(key)) continue;
        choices.set(key, { key, name: sessions[key]?.name || nodeLabel(id), time: sessions[key]?.updated_at });
      }
    }
  }
  const latest = latestNodeRun(nodeRuns, node.id);
  const name = node.name || nodeLabel(node.id);
  const workspacePath = (latest?.worktree_path ?? "").trim();
  const workspaceBranch = (latest?.worktree_branch ?? "").trim();
  const workspaceText = workspacePath
    ? `${t("task.runView.workspace")}: ${workspacePath}${workspaceBranch ? ` (${workspaceBranch})` : ""}`
    : "";

  const runSessionOperation = async (
    operation: Exclude<WorkflowNodeSessionOperation, "unbind">,
    sessionKey?: string,
    target?: string,
  ) => {
    if (!onSessionOperation || sessionBusy) return;
    setSessionBusy(true);
    setSessionError("");
    try {
      const previous = current && (sessions[current]?.name || t("task.runView.currentSession"));
      const label = t(operation === "new_session" ? "task.runView.createBind" :
        current ? "task.runView.switchBind" : "task.runView.bindSession");
      const message = [
        t("task.runView.confirmChange", { action: label, node: name }),
        previous && (target ? previous + " → " + target : previous),
        !previous && target,
        previous && t("task.runView.keepSession"),
        status === "running" && t("task.runView.interruptSession"),
      ].filter(Boolean).join("\n");
      if (!await confirmSessionChange({ message, confirmLabel: label })) return;
      await onSessionOperation(operation, sessionKey);
      setMenu(null);
    } catch (err) {
      setSessionError(t("task.runView.sessionOperationFailed", {
        error: err instanceof Error ? err.message : String(err),
      }));
    } finally {
      setSessionBusy(false);
    }
  };

  return (
    <div data-testid="run-graph-detail" style={detailStyle}>
      <NodeSettings key={node.id} id={node.id} agent={latest?.agent} model={latest?.model} heading={<>
        {hideTitle ? null : <span style={detailTitleStyle}>{name}</span>}
        <span style={{ ...statusLabelStyle, color: statusColor }}>{nodeRunStatusLabel(status, t)}</span>
      </>}>
        {nodeShowsNotRunYet(status, runs.length) ? <div style={hintStyle}>{t("task.runView.nodePending")}</div> : null}
        {statusHintKey ? <div style={hintStyle}>{t(statusHintKey)}</div> : null}
        {workspaceText ? (
          <div data-testid="node-detail-workspace" style={hintStyle}>{workspaceText}</div>
        ) : null}

        {current && (
          <div data-testid="node-current-session" style={{ display: "flex", gap: 7, alignItems: "flex-start" }}>
            <button type="button" data-testid={`run-graph-session-${current}`} style={sessionButtonStyle}
              title={t("task.runView.openSession")} aria-label={t("task.runView.openSession")}
              disabled={!onOpenSession} onClick={() => onOpenSession?.(current)}>
              <SessionTypeIcon type="task" color="var(--accent-color)" agent={latest?.agent || ""} />
            </button>
            <div style={{ minWidth: 0, paddingTop: 3 }}>
              <div style={{ fontSize: 13, fontWeight: 600, lineHeight: "20px", overflowWrap: "anywhere" }}>
                {sessions[current]?.name || t("task.runView.currentSession")}
              </div>
              {tail?.key === current && tail.text && (
                <div style={{ color: "var(--text-secondary)", marginTop: 2, fontSize: 12, lineHeight: 1.5,
                  overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{tail.text}</div>
              )}
            </div>
          </div>
        )}
        {onSessionOperation && (!kind || kind === "agent") && (
          <div style={sessionControlRowStyle}>
            <button type="button" data-testid="bind-node-session" aria-expanded={!!menu}
              disabled={sessionBusy || !latest} style={sessionActionButtonStyle}
              onClick={() => setMenu(menu ? null : "actions")}>
              {t(current ? "task.runView.changeBinding" : "task.runView.bindSession")}
            </button>
          </div>
        )}
        {menu && onSessionOperation && (
          <NodeSessionMenu current={current} choosing={menu === "sessions"} busy={sessionBusy} items={[...choices.values()]}
            onChoose={value => setMenu(value ? "sessions" : "actions")}
            onOpen={onOpenSession} onNew={() => void runSessionOperation("new_session")}
            onBind={(key, title) => void runSessionOperation(history.includes(key) ? "restore_history" : "bind", key, title)} />
        )}

        {sessionError ? (
          <div data-testid="node-session-op-error" role="alert" style={errorStyle}>{sessionError}</div>
        ) : null}
        {latest?.error?.trim() ? (
          <div role="alert" style={errorStyle}>{latest.error}</div>
        ) : null}
      </NodeSettings>
      {history.length > 0 && (
        <div data-testid="node-session-history" style={{ borderTop: "1px solid var(--border-color)" }}>
          <button type="button" aria-expanded={historyOpen} onClick={() => setHistoryOpen(!historyOpen)}
            style={{ ...historyRow, justifyContent: "space-between" }}>
            {t("task.runView.sessionHistory")} · {history.length}
            <ChevronIcon open={historyOpen} />
          </button>
          {historyOpen && <div style={{ maxHeight: 200, overflowY: "auto" }}>
            {nodeSessionHistory(nodeRuns, node.id).map(({ sessionKey, switchedAt }) => {
              const item = sessions[sessionKey];
              const time = Date.parse(switchedAt || item?.updated_at || "");
              return (
                <button key={sessionKey} type="button" style={historyRow} disabled={!onOpenSession}
                  onClick={() => onOpenSession?.(sessionKey)}>
                  <SessionTypeIcon type="task" color="var(--accent-color)" agent={item?.agent || ""} />
                  <span style={{ flex: 1, overflow: "hidden", whiteSpace: "nowrap", textOverflow: "ellipsis" }}>
                    {item?.name || t("task.runView.openSession")}
                  </span>
                  {Number.isFinite(time) && <time title={new Date(time).toLocaleString(locale)}
                    style={{ fontSize: 12, color: "var(--text-secondary)" }}>{sessionTime(time, locale)}</time>}
                </button>
              );
            })}
          </div>}
        </div>
      )}
    </div>
  );
}

const detailStyle: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  borderRadius: 8,
  padding: "7px 11px",
  display: "flex",
  flexDirection: "column",
  gap: 7,
};

const detailTitleStyle: React.CSSProperties = {
  fontSize: 13,
  fontWeight: 600,
  color: "var(--text-color)",
  minWidth: 0,
  overflow: "hidden",
  textOverflow: "ellipsis",
  whiteSpace: "nowrap",
};

const sessionControlRowStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: 18,
  flexWrap: "wrap",
};

const sessionActionButtonStyle: React.CSSProperties = {
  border: 0,
  background: "transparent",
  padding: "7px 0",
  fontSize: 12,
  cursor: "pointer",
  color: "var(--accent-color)",
};

const statusLabelStyle: React.CSSProperties = {
  fontSize: 12,
  fontWeight: 500,
  flexShrink: 0,
};

const sessionButtonStyle: React.CSSProperties = {
  display: "inline-flex",
  alignItems: "center",
  gap: 4,
  border: "none",
  justifyContent: "center",
  flex: "0 0 26px",
  height: 26,
  maxWidth: "100%",
  overflowWrap: "anywhere",
  background: "transparent",
  color: "var(--text-color)",
  padding: 0,
  fontSize: 12,
  cursor: "pointer",
};

const errorStyle: React.CSSProperties = {
  fontSize: 12,
  color: "var(--status-bad)",
  whiteSpace: "pre-wrap",
};

const hintStyle: React.CSSProperties = {
  fontSize: 12,
  color: "var(--text-secondary)",
};

const historyRow: React.CSSProperties = {
  display: "flex", alignItems: "center", gap: 6, width: "100%", padding: "6px 10px 6px 0",
  border: 0, background: "transparent", minHeight: 34, color: "inherit", textAlign: "left",
  cursor: "pointer", fontSize: 13,
};
