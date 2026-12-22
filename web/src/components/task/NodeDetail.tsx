import React, { useState } from "react";
import { useI18n } from "../../i18n/index";
import type { MessageKey } from "../../i18n";
import type { NodeRunPayload, WorkflowNodeSessionOperation } from "../../shared/taskComments";
import { SessionTypeIcon } from "../common/SessionTypeIcon";
import {
  latestNodeRun,
  latestNodeRunForSession,
  nodeSessionHistory,
  nodeSessionSplit,
  nodesSharingSession,
  nodeShowsNotRunYet,
} from "./runGraphModel";
import { readablePayload } from "./runTimelinePayload";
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

function nodeOutputView(output: NodeRunPayload["output"]): {
  text: string;
  items: string[];
  fields: Array<{ key: string; value: string }>;
} {
  if (typeof output === "string") {
    const text = output.trim();
    return { text, items: [], fields: [] };
  }
  return readablePayload(output);
}

export function NodeDetail({
  node,
  nodeLabel,
  status,
  nodeRuns,
  nodeIDs,
  onOpenSession,
  onSessionOperation,
  hideTitle = false,
}: NodeDetailProps) {
  const { t } = useI18n();
  const [bindSessionKey, setBindSessionKey] = useState("");
  const [switchReason, setSwitchReason] = useState("");
  const [sessionBusy, setSessionBusy] = useState(false);
  const [sessionError, setSessionError] = useState("");
  const statusColor = nodeRunStatusColor(status);
  const statusHintKey = NODE_STATUS_HINT_KEYS[status];
  const runs = nodeRuns.filter((row) => row.graph_node_id === node.id);
  const { current } = nodeSessionSplit(nodeRuns, node.id);
  const history = nodeSessionHistory(nodeRuns, node.id);
  const latest = latestNodeRun(nodeRuns, node.id);
  const name = node.name || nodeLabel(node.id);
  const output = nodeOutputView(latest?.output);
  const hasOutput = Boolean(output.text || output.items.length > 0 || output.fields.length > 0);
  const bindingParts: string[] = [];
  if (latest?.agent?.trim()) bindingParts.push(`${t("task.runView.agent")}: ${latest.agent.trim()}`);
  if (latest?.model?.trim()) bindingParts.push(`${t("task.runView.model")}: ${latest.model.trim()}`);
  const workspacePath = (latest?.worktree_path ?? "").trim();
  const workspaceBranch = (latest?.worktree_branch ?? "").trim();
  const workspaceText = workspacePath
    ? `${t("task.runView.workspace")}: ${workspacePath}${workspaceBranch ? ` (${workspaceBranch})` : ""}`
    : "";

  const runSessionOperation = async (
    operation: WorkflowNodeSessionOperation,
    sessionKey?: string,
  ) => {
    if (!onSessionOperation || sessionBusy) return;
    if (operation === "bind" && !bindSessionKey.trim()) {
      setSessionError(t("task.runView.bindSessionRequired"));
      return;
    }
    setSessionBusy(true);
    setSessionError("");
    try {
      await onSessionOperation(operation, sessionKey ?? bindSessionKey.trim(), switchReason.trim());
      if (operation === "bind") setBindSessionKey("");
    } catch (err) {
      setSessionError(t("task.runView.sessionOperationFailed", {
        error: err instanceof Error ? err.message : String(err),
      }));
    } finally {
      setSessionBusy(false);
    }
  };

  const renderSession = (
    sessionKey: string,
    meta?: { switchedAt?: string; reason?: string },
    restorable = false,
  ) => {
    const sessionRun = latestNodeRunForSession(nodeRuns, node.id, sessionKey);
    const shared = nodesSharingSession(nodeRuns, nodeIDs, sessionKey).filter((id) => id !== node.id);
    return (
      <div key={sessionKey} style={sessionRowStyle}>
        <button
          type="button"
          data-testid={`run-graph-session-${sessionKey}`}
          onClick={() => onOpenSession?.(sessionKey)}
          disabled={!onOpenSession}
          style={sessionButtonStyle}
        >
          <SessionTypeIcon type="task" agent={sessionRun?.agent || latest?.agent || ""} />
          <span>{t("task.runView.openSession")}</span>
        </button>
        {onSessionOperation && restorable ? (
          <button
            type="button"
            data-testid={`restore-node-session-${sessionKey}`}
            onClick={() => void runSessionOperation("restore_history", sessionKey)}
            disabled={sessionBusy}
            style={sessionActionButtonStyle}
          >
            {t("task.runView.restoreSession")}
          </button>
        ) : null}
        {shared.length > 0 ? (
          <span style={hintStyle}>
            {t("task.runView.sharedSession", { nodes: shared.map(nodeLabel).join("、") })}
          </span>
        ) : null}
        {meta?.switchedAt ? (
          <span style={hintStyle}>{t("task.runView.sessionSwitchedAt", { time: meta.switchedAt })}</span>
        ) : null}
        {meta?.reason ? (
          <span style={hintStyle}>{t("task.runView.sessionSwitchReason", { reason: meta.reason })}</span>
        ) : null}
      </div>
    );
  };

  return (
    <div data-testid="run-graph-detail" style={detailStyle}>
      <div style={detailHeaderStyle}>
        {hideTitle ? null : <span style={detailTitleStyle}>{name}</span>}
        <span style={{ ...statusLabelStyle, color: statusColor }}>{nodeRunStatusLabel(status, t)}</span>
      </div>

      {nodeShowsNotRunYet(status, runs.length) ? <div style={hintStyle}>{t("task.runView.nodePending")}</div> : null}
      {statusHintKey ? <div style={hintStyle}>{t(statusHintKey)}</div> : null}
      {bindingParts.length > 0 ? (
        <div data-testid="node-detail-binding" style={hintStyle}>{bindingParts.join(" · ")}</div>
      ) : null}
      {workspaceText ? (
        <div data-testid="node-detail-workspace" style={hintStyle}>{workspaceText}</div>
      ) : null}

      {runs.length > 0 ? (
        current || history.length > 0 ? (
          <div style={sessionListStyle}>
            <div data-testid="node-current-session">
              <div style={sessionSectionLabelStyle}>{t("task.runView.currentSession")}</div>
              {current ? renderSession(current) : <div style={hintStyle}>{t("task.runView.noSession")}</div>}
              {onSessionOperation ? (
                <div data-testid="node-session-controls" style={sessionControlsStyle}>
                  <div style={sessionControlRowStyle}>
                    {current ? (
                      <button
                        type="button"
                        data-testid="unbind-node-session"
                        onClick={() => void runSessionOperation("unbind")}
                        disabled={sessionBusy}
                        style={sessionActionButtonStyle}
                      >
                        {t("task.runView.unbindSession")}
                      </button>
                    ) : null}
                    <button
                      type="button"
                      data-testid="new-node-session"
                      onClick={() => void runSessionOperation("new_session")}
                      disabled={sessionBusy}
                      style={sessionActionButtonStyle}
                    >
                      {t("task.runView.newSession")}
                    </button>
                  </div>
                  <div style={sessionControlRowStyle}>
                    <input
                      data-testid="bind-node-session-key"
                      value={bindSessionKey}
                      onChange={(event) => setBindSessionKey(event.target.value)}
                      placeholder={t("task.runView.bindSessionPlaceholder")}
                      disabled={sessionBusy}
                      style={sessionInputStyle}
                    />
                    <button
                      type="button"
                      data-testid="bind-node-session"
                      onClick={() => void runSessionOperation("bind")}
                      disabled={sessionBusy}
                      style={sessionActionButtonStyle}
                    >
                      {t("task.runView.bindSession")}
                    </button>
                  </div>
                  <input
                    data-testid="node-session-reason"
                    value={switchReason}
                    onChange={(event) => setSwitchReason(event.target.value)}
                    placeholder={t("task.runView.sessionChangeReason")}
                    disabled={sessionBusy}
                    style={sessionInputStyle}
                  />
                </div>
              ) : null}
            </div>
            <div data-testid="node-session-history">
              <div style={sessionSectionLabelStyle}>{t("task.runView.sessionHistory")}</div>
              {history.length > 0
                ? history.map((entry) => renderSession(entry.sessionKey, entry, true))
                : <div style={hintStyle}>{t("task.runView.noSessionHistory")}</div>}
            </div>
          </div>
        ) : (
          <div style={hintStyle}>{t("task.runView.noSession")}</div>
        )
      ) : null}

      {hasOutput ? (
        <div data-testid="node-detail-output" style={outputStyle}>
          <div style={sessionSectionLabelStyle}>{t("task.runView.nodeOutput")}</div>
          {output.text ? <div style={outputTextStyle}>{output.text}</div> : null}
          {output.items.length > 0 ? (
            <ul style={outputListStyle}>
              {output.items.map((item, index) => <li key={index}>{item}</li>)}
            </ul>
          ) : null}
          {output.fields.map((field) => (
            <div key={field.key} style={outputFieldStyle}>
              <span style={outputFieldKeyStyle}>{field.key}</span>
              <span>{field.value}</span>
            </div>
          ))}
        </div>
      ) : null}

      {sessionError ? (
        <div data-testid="node-session-op-error" role="alert" style={errorStyle}>{sessionError}</div>
      ) : null}
      {latest?.error?.trim() ? (
        <div role="alert" style={errorStyle}>{latest.error}</div>
      ) : null}
    </div>
  );
}

const detailStyle: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  borderRadius: 8,
  padding: "5px 10px",
  display: "flex",
  flexDirection: "column",
  gap: 3,
};

const detailHeaderStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: 6,
  minWidth: 0,
};

const detailTitleStyle: React.CSSProperties = {
  fontSize: 11,
  fontWeight: 700,
  color: "var(--text-color)",
  minWidth: 0,
  overflow: "hidden",
  textOverflow: "ellipsis",
  whiteSpace: "nowrap",
};

const sessionControlsStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 4,
  marginTop: 4,
};

const sessionControlRowStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: 4,
  flexWrap: "wrap",
};

const sessionActionButtonStyle: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  background: "transparent",
  borderRadius: 6,
  padding: "2px 7px",
  fontSize: 10,
  cursor: "pointer",
  color: "var(--accent-color)",
};

const sessionInputStyle: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  background: "transparent",
  borderRadius: 6,
  padding: "2px 6px",
  fontSize: 10,
  color: "var(--text-color)",
  minWidth: 120,
  flex: "1 1 120px",
};

const statusLabelStyle: React.CSSProperties = {
  fontSize: 10,
  fontWeight: 700,
  flexShrink: 0,
};

const sessionListStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 5,
};

const sessionSectionLabelStyle: React.CSSProperties = {
  fontSize: 10,
  fontWeight: 700,
  color: "var(--text-secondary)",
  marginBottom: 2,
};

const outputStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 2,
  fontSize: 10,
};

const outputTextStyle: React.CSSProperties = {
  whiteSpace: "pre-wrap",
  color: "var(--text-color)",
};

const outputListStyle: React.CSSProperties = {
  margin: 0,
  paddingLeft: 16,
};

const outputFieldStyle: React.CSSProperties = {
  display: "flex",
  gap: 6,
  flexWrap: "wrap",
};

const outputFieldKeyStyle: React.CSSProperties = {
  fontWeight: 600,
  color: "var(--text-secondary)",
};

const sessionRowStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: 6,
  flexWrap: "wrap",
};

const sessionButtonStyle: React.CSSProperties = {
  display: "inline-flex",
  alignItems: "center",
  gap: 4,
  border: "1px solid var(--border-color)",
  borderRadius: 999,
  background: "transparent",
  color: "var(--text-color)",
  padding: "1px 8px",
  fontSize: 10,
  cursor: "pointer",
};

const errorStyle: React.CSSProperties = {
  fontSize: 10,
  color: "var(--status-bad)",
  whiteSpace: "pre-wrap",
};

const hintStyle: React.CSSProperties = {
  fontSize: 10,
  color: "var(--text-secondary)",
};