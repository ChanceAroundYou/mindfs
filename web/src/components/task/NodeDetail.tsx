import React from "react";
import { useI18n } from "../../i18n/index";
import type { MessageKey } from "../../i18n";
import type { NodeRunPayload } from "../../shared/taskComments";
import { SessionTypeIcon } from "../common/SessionTypeIcon";
import { RunNodeRunRow } from "./RunNodeRunRow";
import {
  latestNodeRun,
  latestNodeRunForSession,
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
  isGate: boolean;
  onOpenSession?: (sessionKey: string) => void;
  onDecideGate?: (nodeRun: NodeRunPayload, decision: "approve" | "reject") => void;
  decidingNodeRunId?: string;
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
  isGate,
  onOpenSession,
  onDecideGate,
  decidingNodeRunId,
  hideTitle = false,
}: NodeDetailProps) {
  const { t } = useI18n();
  const statusColor = nodeRunStatusColor(status);
  const statusHintKey = NODE_STATUS_HINT_KEYS[status];
  const runs = nodeRuns.filter((row) => row.node_id === node.id);
  const gateRuns = isGate ? runs.filter((row) => row.status === "waiting_user") : [];
  const { current, history } = nodeSessionSplit(nodeRuns, node.id);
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

  const renderSession = (sessionKey: string) => {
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
        {shared.length > 0 ? (
          <span style={hintStyle}>
            {t("task.runView.sharedSession", { nodes: shared.map(nodeLabel).join("、") })}
          </span>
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

      {gateRuns.map((row) => (
        <RunNodeRunRow
          key={row.id}
          nodeRun={row}
          displayName={name}
          isGate
          deciding={decidingNodeRunId === row.id}
          onOpenSession={onOpenSession}
          onDecideGate={onDecideGate}
        />
      ))}

      {gateRuns.length === 0 && runs.length > 0 ? (
        current || history.length > 0 ? (
          <div style={sessionListStyle}>
            <div data-testid="node-current-session">
              <div style={sessionSectionLabelStyle}>{t("task.runView.currentSession")}</div>
              {current ? renderSession(current) : <div style={hintStyle}>{t("task.runView.noSession")}</div>}
            </div>
            <div data-testid="node-session-history">
              <div style={sessionSectionLabelStyle}>{t("task.runView.sessionHistory")}</div>
              {history.length > 0
                ? history.map((sessionKey) => renderSession(sessionKey))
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