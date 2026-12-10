import React, { useMemo, useState } from "react";
import { useI18n } from "../../i18n/index";
import type { MessageKey } from "../../i18n";
import type { NodeRunPayload, WorkflowRunPayload } from "../../shared/taskComments";
import { SessionTypeIcon } from "../common/SessionTypeIcon";
import { RunNodeRunRow } from "./RunNodeRunRow";
import {
  buildRunGraphLayout,
  latestNodeRun,
  nodeRunStatus,
  nodeSessionKeys,
  nodesSharingSession,
  nodeShowsNotRunYet,
  RUN_NODE_HEIGHT,
  RUN_NODE_WIDTH,
} from "./runGraphModel";
import { nodeRunStatusColor, nodeRunStatusLabel } from "./runTimelineModel";

// 运行图：只到节点级。
//
// 每个节点绑的是会话语义（一个节点可能换过会话，几个节点也可能共用同一个
// 会话），所以节点详情只给会话入口和失败原因，具体的输入/输出/回合过程都去
// 会话里看。HumanGate 例外：审批问题本身和批准/退回按钮必须留在节点上。
//
// 图从上往下排（依赖在上、后继在下），超过最大高度后在内部滚动。

export type RunGraphViewProps = {
  graph: WorkflowRunPayload["graph"];
  nodeStates?: Record<string, string> | null;
  nodeRuns: NodeRunPayload[];
  nodeNames?: Record<string, string>;
  nodeKinds?: Record<string, string>;
  onOpenSession?: (sessionKey: string) => void;
  onDecideGate?: (nodeRun: NodeRunPayload, decision: "approve" | "reject") => void;
  decidingNodeRunId?: string;
};

const NODE_KIND_KEYS: Record<string, MessageKey> = {
  agent: "task.runTimeline.nodeKind.agent",
  human_gate: "task.runTimeline.nodeKind.humanGate",
  notify: "task.runTimeline.nodeKind.notify",
};

const NODE_STATUS_HINT_KEYS: Record<string, MessageKey> = {
  unknown: "task.runView.hint.unknown",
  cancelled: "task.runView.hint.cancelled",
};

export function RunGraphView({
  graph,
  nodeStates,
  nodeRuns,
  nodeNames = {},
  nodeKinds = {},
  onOpenSession,
  onDecideGate,
  decidingNodeRunId,
}: RunGraphViewProps) {
  const { t } = useI18n();
  const layout = useMemo(() => buildRunGraphLayout(graph), [graph]);
  const [selected, setSelected] = useState<string | null>(null);

  if (layout.nodes.length === 0) {
    return <div style={hintStyle}>{t("task.runView.graphUnavailable")}</div>;
  }

  const selectedNode = layout.nodes.find((node) => node.id === selected) ?? null;
  const nodeLabel = (nodeID: string) =>
    nodeNames[nodeID] || layout.nodes.find((node) => node.id === nodeID)?.name || nodeID;

  return (
    <div data-testid="run-graph" style={containerStyle}>
      <div data-testid="run-graph-scroll" style={scrollStyle}>
        <div style={{ position: "relative", width: layout.width, height: layout.height }}>
          <svg
            width={layout.width}
            height={layout.height}
            viewBox={`0 0 ${layout.width} ${layout.height}`}
            style={svgStyle}
            aria-hidden
          >
            <defs>
              <marker id="run-graph-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="5" markerHeight="5" orient="auto-start-reverse">
                <path d="M 0 0 L 10 5 L 0 10 z" fill="var(--border-color)" />
              </marker>
            </defs>
            {layout.edges.map((edge, index) => {
              const bend = Math.max(16, Math.abs(edge.y2 - edge.y1) / 2);
              const path = `M ${edge.x1} ${edge.y1} C ${edge.x1} ${edge.y1 + bend}, ${edge.x2} ${edge.y2 - bend}, ${edge.x2} ${edge.y2}`;
              return (
                <g key={`${edge.from}-${edge.to}-${index}`}>
                  <path
                    d={path}
                    fill="none"
                    stroke="var(--border-color)"
                    strokeWidth={1.2}
                    markerEnd="url(#run-graph-arrow)"
                  />
                  {edge.route ? (
                    <text
                      x={(edge.x1 + edge.x2) / 2 + 4}
                      y={(edge.y1 + edge.y2) / 2}
                      fill="var(--text-secondary)"
                      fontSize={9}
                      textAnchor="start"
                    >
                      {edge.route}
                    </text>
                  ) : null}
                </g>
              );
            })}
          </svg>
          {layout.nodes.map((node) => {
            const status = nodeRunStatus(node.id, nodeStates, nodeRuns);
            const color = nodeRunStatusColor(status);
            const kindKey = node.kind ? NODE_KIND_KEYS[node.kind] : undefined;
            const name = node.name || nodeNames[node.id] || node.id;
            const isSelected = selected === node.id;
            return (
              <button
                key={node.id}
                type="button"
                data-testid={`run-graph-node-${node.id}`}
                data-status={status}
                aria-pressed={isSelected}
                onClick={() => setSelected((current) => (current === node.id ? null : node.id))}
                title={`${name} · ${nodeRunStatusLabel(status, t)}`}
                style={{
                  ...nodeStyle,
                  left: node.x,
                  top: node.y,
                  width: RUN_NODE_WIDTH,
                  height: RUN_NODE_HEIGHT,
                  borderColor: isSelected ? color : "var(--border-color)",
                  boxShadow: isSelected ? `0 0 0 1px ${color}` : "none",
                }}
              >
                <span style={{ ...dotStyle, background: color }} aria-hidden />
                <span style={nameStyle}>{name}</span>
                <span style={metaStyle}>
                  {/* 绝大多数节点是 agent；「执行」在每张卡片上重复一遍没有信息量，
                      只在审批/通知这类非默认类型前保留类型名。 */}
                  {node.kind && node.kind !== "agent" ? `${kindKey ? t(kindKey) : node.kind} · ` : ""}
                  <span style={{ color }}>{nodeRunStatusLabel(status, t)}</span>
                </span>
              </button>
            );
          })}
        </div>
      </div>

      {selectedNode ? (
        <NodeDetail
          node={selectedNode}
          nodeLabel={nodeLabel}
          status={nodeRunStatus(selectedNode.id, nodeStates, nodeRuns)}
          nodeRuns={nodeRuns}
          nodeIDs={layout.nodes.map((node) => node.id)}
          isGate={nodeKinds[selectedNode.id] === "human_gate"}
          onOpenSession={onOpenSession}
          onDecideGate={onDecideGate}
          decidingNodeRunId={decidingNodeRunId}
        />
      ) : (
        <div style={hintStyle}>{t("task.runView.selectNode")}</div>
      )}
    </div>
  );
}

type NodeDetailProps = {
  node: { id: string; name?: string };
  nodeLabel: (nodeID: string) => string;
  status: string;
  nodeRuns: NodeRunPayload[];
  nodeIDs: string[];
  isGate: boolean;
  onOpenSession?: (sessionKey: string) => void;
  onDecideGate?: (nodeRun: NodeRunPayload, decision: "approve" | "reject") => void;
  decidingNodeRunId?: string;
};

function NodeDetail({
  node,
  nodeLabel,
  status,
  nodeRuns,
  nodeIDs,
  isGate,
  onOpenSession,
  onDecideGate,
  decidingNodeRunId,
}: NodeDetailProps) {
  const { t } = useI18n();
  const statusColor = nodeRunStatusColor(status);
  const statusHintKey = NODE_STATUS_HINT_KEYS[status];
  const runs = nodeRuns.filter((row) => row.node_id === node.id);
  const gateRuns = isGate ? runs.filter((row) => row.status === "waiting_user") : [];
  const sessions = nodeSessionKeys(nodeRuns, node.id);
  const latest = latestNodeRun(nodeRuns, node.id);
  const name = node.name || nodeLabel(node.id);

  return (
    <div data-testid="run-graph-detail" style={detailStyle}>
      <div style={detailHeaderStyle}>
        <span style={detailTitleStyle}>{name}</span>
        <span style={{ ...statusLabelStyle, color: statusColor }}>{nodeRunStatusLabel(status, t)}</span>
      </div>

      {nodeShowsNotRunYet(status, runs.length) ? <div style={hintStyle}>{t("task.runView.nodePending")}</div> : null}
      {statusHintKey ? <div style={hintStyle}>{t(statusHintKey)}</div> : null}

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
        sessions.length > 0 ? (
          <div style={sessionListStyle}>
            {sessions.map((sessionKey) => {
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
                    <SessionTypeIcon type="task" agent={latest?.agent || ""} />
                    <span>{t("task.runView.openSession")}</span>
                  </button>
                  {shared.length > 0 ? (
                    <span style={hintStyle}>
                      {t("task.runView.sharedSession", { nodes: shared.map(nodeLabel).join("、") })}
                    </span>
                  ) : null}
                </div>
              );
            })}
          </div>
        ) : (
          <div style={hintStyle}>{t("task.runView.noSession")}</div>
        )
      ) : null}

      {latest?.error?.trim() ? (
        <div role="alert" style={errorStyle}>{latest.error}</div>
      ) : null}
    </div>
  );
}

const containerStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 6,
  minWidth: 0,
};

// 图可以比面板宽/高：限制最大高度，滚动留在图内部，不把整页顶长。
const scrollStyle: React.CSSProperties = {
  width: "100%",
  maxHeight: 320,
  overflow: "auto",
  paddingBottom: 2,
};

const svgStyle: React.CSSProperties = {
  position: "absolute",
  inset: 0,
  pointerEvents: "none",
};

const nodeStyle: React.CSSProperties = {
  position: "absolute",
  display: "flex",
  flexDirection: "column",
  alignItems: "flex-start",
  justifyContent: "center",
  gap: 1,
  padding: "4px 8px 4px 10px",
  borderRadius: 8,
  border: "1px solid var(--border-color)",
  background: "var(--bg-color, rgba(127,127,127,0.04))",
  cursor: "pointer",
  textAlign: "left",
  overflow: "hidden",
};

const dotStyle: React.CSSProperties = {
  position: "absolute",
  left: 0,
  top: 0,
  bottom: 0,
  width: 3,
  borderRadius: "8px 0 0 8px",
};

const nameStyle: React.CSSProperties = {
  fontSize: 12,
  fontWeight: 700,
  color: "var(--text-color)",
  maxWidth: "100%",
  overflow: "hidden",
  textOverflow: "ellipsis",
  whiteSpace: "nowrap",
};

const metaStyle: React.CSSProperties = {
  fontSize: 10,
  color: "var(--text-secondary)",
  maxWidth: "100%",
  overflow: "hidden",
  textOverflow: "ellipsis",
  whiteSpace: "nowrap",
};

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
  gap: 3,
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