import type { Edge, Node } from "@xyflow/react";
import type { WorkflowGraph, WorkflowNodeDef, WorkflowNodeKind } from "../../../shared/workflowModel";
import { generateReactFlowNodeStyle, getConditionalEdgeStyle, EDGE_STYLE_CONFIG } from "../workflowNodeStyles";

// ReactFlow <-> WorkflowGraph 的纯转换。顶层画布与 Loop 子画布共用，
// 保证两边对位置/边/参数的序列化完全一致（尤其是拖动不携带业务参数）。

export function flowNodes(
  graph: WorkflowGraph,
  labels: Record<string, string>,
  opts?: { lockedNodeIDs?: ReadonlySet<string> },
): Node[] {
  const lockedNodeIDs = opts?.lockedNodeIDs;
  return (graph.nodes || []).map((n, i) => {
    const locked = lockedNodeIDs?.has(n.id) ?? false;
    return {
      id: n.id,
      type: "workflowNode",
      position: n.position ?? { x: 80 + (i % 4) * 230, y: 80 + Math.floor(i / 4) * 150 },
      data: {
        label: n.name || labels[n.kind] || n.kind,
        kind: n.kind,
        locked,
      },
      // 锁定节点不能拖动/连线/删除（run 模式里已触发的历史节点）。
      draggable: !locked,
      connectable: !locked,
      deletable: !locked,
      style: {
        ...generateReactFlowNodeStyle(n.kind),
        cursor: locked ? "not-allowed" : "pointer",
        ...(locked ? { opacity: 0.55, filter: "grayscale(0.45)" } : {}),
      },
    };
  });
}

export function flowEdges(graph: WorkflowGraph, opts?: { lockedNodeIDs?: ReadonlySet<string> }): Edge[] {
  const lockedNodeIDs = opts?.lockedNodeIDs;
  return (graph.edges || []).map((e) => {
    const conditionalStyle = getConditionalEdgeStyle(e.route);
    // 冻结节点参与的边不可删除（run 模式）：历史边是已发生的事实。
    const locked = lockedNodeIDs ? lockedNodeIDs.has(e.from) || lockedNodeIDs.has(e.to) : false;
    return {
      id: `${e.from}->${e.to}${e.route ? `:${e.route}` : ""}`,
      source: e.from,
      target: e.to,
      label: e.route || undefined,
      deletable: !locked,
      style: {
        stroke: conditionalStyle.stroke || EDGE_STYLE_CONFIG.stroke,
        strokeWidth: EDGE_STYLE_CONFIG.strokeWidth,
      },
      animated: EDGE_STYLE_CONFIG.animated,
      type: EDGE_STYLE_CONFIG.type,
    };
  });
}

/**
 * 把锁定状态补丁到已有 flow 节点/边上（不动位置）。
 * 冻结集合单独变化时（节点刚被触发、冲突恢复刷新）用它，而不是重建整表——
 * 重建会把用户正在拖的位置重置回 graph 里的旧坐标。
 */
export function patchFlowNodeLock(node: Node, locked: boolean): Node {
  if (Boolean(node.data?.locked) === locked) return node;
  return {
    ...node,
    draggable: !locked,
    connectable: !locked,
    deletable: !locked,
    data: { ...node.data, locked },
    style: {
      ...node.style,
      cursor: locked ? "not-allowed" : "pointer",
      opacity: locked ? 0.55 : undefined,
      filter: locked ? "grayscale(0.45)" : undefined,
    },
  };
}

export function patchFlowEdgeLock(edge: Edge, locked: boolean): Edge {
  if (Boolean(edge.deletable) === !locked) return edge;
  return { ...edge, deletable: !locked };
}

/** 业务字段（kind/params/name）只从旧图取，flow 只贡献 id、位置与连线。 */
export function graphFrom(nodes: Node[], edges: Edge[], prev: WorkflowGraph): WorkflowGraph {
  const defs: WorkflowNodeDef[] = nodes.map((n) => {
    const old = (prev.nodes || []).find((d) => d.id === n.id);
    return {
      id: n.id,
      name: old?.name ?? "",
      kind: (old?.kind ?? "agent") as WorkflowNodeKind,
      params: old?.params ?? {},
      position: { x: n.position.x, y: n.position.y },
    };
  });
  return {
    ...prev,
    nodes: defs,
    edges: edges.map((e) => ({
      from: e.source,
      to: e.target,
      ...(typeof e.label === "string" && e.label ? { route: e.label } : {}),
    })),
  };
}