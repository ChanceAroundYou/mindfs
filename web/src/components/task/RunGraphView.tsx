import React, { useMemo, useState } from "react";
import { useI18n } from "../../i18n/index";
import type { MessageKey } from "../../i18n";
import type { NodeRunPayload, WorkflowRunPayload } from "../../shared/taskComments";
import { RunNodeRunRow } from "./RunNodeRunRow";
import {
  buildRunGraphLayout,
  nodeRunStatus,
  RUN_NODE_HEIGHT,
  RUN_NODE_WIDTH,
} from "./runGraphModel";
import { nodeRunStatusColor, nodeRunStatusLabel } from "./runTimelineModel";

// 一轮运行的只读执行图：节点按依赖分层，同一层 = 可以并行。
//
// 图不是装饰：执行记录本来就是 DAG，平铺列表会把它讲成一条线。这里直接复用
// Run 快照里的 graph.nodes/edges（含条件边的 route 标签）和 node_states，
// 不重新推断结构，也不引入第二个取数端点。
//
// 静态 SVG + 绝对定位节点，不用画布编辑器：任务卡里的运行视图是展示，不需要
// 拖拽/缩放，也不想把编辑器状态带进对话流。移动端靠横向滚动看完整层数。

export type RunGraphViewProps = {
  graph?: WorkflowRunPayload["graph"] | null;
  nodeStates?: Record<string, string> | null;
  nodeRuns: NodeRunPayload[];
  nodeNames: Record<string, string>;
  nodeKinds: Record<string, string>;
  onOpenSession?: (sessionKey: string) => void;
  onDecideGate?: (nodeRun: NodeRunPayload, decision: "approve" | "reject") => void;
  decidingNodeRunId?: string;
};

const KIND_KEYS: Record<string, MessageKey> = {
  agent: "task.workflowCanvas.kind.agent",
  condition: "task.workflowCanvas.kind.condition",
  human_gate: "task.workflowCanvas.kind.human_gate",
  loop: "task.workflowCanvas.kind.loop",
  notify: "task.workflowCanvas.kind.notify",
};

export function RunGraphView({
  graph,
  nodeStates,
  nodeRuns,
  nodeNames,
  nodeKinds,
  onOpenSession,
  onDecideGate,
  decidingNodeRunId,
}: RunGraphViewProps) {
  const { t } = useI18n();
  const layout = useMemo(() => buildRunGraphLayout(graph), [graph]);
  const [selected, setSelected] = useState<string | null>(null);

  if (layout.nodes.length === 0) {
    return (
      <div data-testid="run-graph-empty" style={{ fontSize: 11, color: "var(--text-secondary)" }}>
        {t("task.runView.graphUnavailable")}
      </div>
    );
  }

  const selectedRuns = selected
    ? nodeRuns.filter((row) => row.node_id === selected)
    : [];
  const selectedNode = selected ? layout.nodes.find((node) => node.id === selected) : undefined;

  return (
    <div data-testid="run-graph" style={containerStyle}>
      <div style={scrollStyle}>
        <div style={{ position: "relative", width: layout.width, height: layout.height }}>
          <svg
            width={layout.width}
            height={layout.height}
            style={svgStyle}
            aria-hidden
          >
            <defs>
              <marker id="run-graph-arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="7" markerHeight="7" orient="auto">
                <path d="M0,0 L8,4 L0,8 z" fill="var(--border-color)" />
              </marker>
            </defs>
            {layout.edges.map((edge) => {
              const bend = Math.max(24, Math.abs(edge.x2 - edge.x1) / 2);
              const path = `M ${edge.x1} ${edge.y1} C ${edge.x1 + bend} ${edge.y1}, ${edge.x2 - bend} ${edge.y2}, ${edge.x2} ${edge.y2}`;
              return (
                <g key={`${edge.from}->${edge.to}`}>
                  <path d={path} fill="none" stroke="var(--border-color)" strokeWidth={1.5} markerEnd="url(#run-graph-arrow)" />
                  {edge.route ? (
                    <text
                      x={(edge.x1 + edge.x2) / 2}
                      y={(edge.y1 + edge.y2) / 2 - 4}
                      fontSize={9}
                      fill="var(--text-secondary)"
                      textAnchor="middle"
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
            const kindKey = node.kind ? KIND_KEYS[node.kind] : undefined;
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
                  {kindKey ? t(kindKey) : node.kind || ""}
                  {node.kind ? " · " : ""}
                  <span style={{ color }}>{nodeRunStatusLabel(status, t)}</span>
                </span>
              </button>
            );
          })}
        </div>
      </div>

      {selectedNode ? (
        <div data-testid="run-graph-detail" style={detailStyle}>
          <div style={detailTitleStyle}>{selectedNode.name || nodeNames[selectedNode.id] || selectedNode.id}</div>
          {selectedRuns.length > 0 ? (
            selectedRuns.map((row) => (
              <RunNodeRunRow
                key={row.id}
                nodeRun={row}
                displayName={selectedNode.name || nodeNames[selectedNode.id] || selectedNode.id}
                isGate={nodeKinds[selectedNode.id] === "human_gate"}
                deciding={decidingNodeRunId === row.id}
                onOpenSession={onOpenSession}
                onDecideGate={onDecideGate}
              />
            ))
          ) : (
            <div style={{ fontSize: 11, color: "var(--text-secondary)" }}>
              {t("task.runView.nodePending")}
            </div>
          )}
        </div>
      ) : (
        <div style={hintStyle}>{t("task.runView.selectNode")}</div>
      )}
    </div>
  );
}

const containerStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 6,
  minWidth: 0,
};

const scrollStyle: React.CSSProperties = {
  width: "100%",
  overflowX: "auto",
  overflowY: "hidden",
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
  padding: "4px 10px",
  display: "flex",
  flexDirection: "column",
  gap: 2,
};

const detailTitleStyle: React.CSSProperties = {
  fontSize: 11,
  fontWeight: 700,
  color: "var(--text-color)",
};

const hintStyle: React.CSSProperties = {
  fontSize: 10,
  color: "var(--text-secondary)",
};