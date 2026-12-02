// 运行视图的图派生规则（纯函数，无 React、无副作用）。
//
// 执行记录不是一条线：WorkflowRun 快照里本来就有 graph.nodes/edges 和
// node_states，节点也能并行。这里只回答三个问题：
//   1. 每一步放在第几层（同一层 = 可以并行）；
//   2. 节点现在是什么状态；
//   3. 这一轮整体走到哪了。
// 真正的判定仍由后端负责，这里只做展示派生。

import type { NodeRunPayload, WorkflowRunPayload } from "../../shared/taskComments";

export type RunGraphNode = { id: string; name?: string; kind?: string };
export type RunGraphEdge = { from?: string; to?: string; route?: string };
export type RunGraphSnapshot = {
  nodes?: RunGraphNode[];
  edges?: RunGraphEdge[];
} | null | undefined;

export const RUN_NODE_WIDTH = 156;
export const RUN_NODE_HEIGHT = 50;
const H_GAP = 48;
const V_GAP = 14;
const PAD = 8;

export type PositionedRunNode = RunGraphNode & {
  /** 列号：同一列里的节点互不依赖，可以并行。 */
  level: number;
  /** 列内序号，决定纵向位置。 */
  row: number;
  x: number;
  y: number;
};

export type PositionedRunEdge = {
  from: string;
  to: string;
  route?: string;
  x1: number;
  y1: number;
  x2: number;
  y2: number;
};

export type RunGraphLayout = {
  nodes: PositionedRunNode[];
  edges: PositionedRunEdge[];
  levels: PositionedRunNode[][];
  width: number;
  height: number;
  /** 最宽一层有多少个节点 = 这一轮最多几路并行。 */
  maxParallel: number;
};

function outgoingByNode(nodes: RunGraphNode[], edges: RunGraphEdge[]): {
  out: Map<string, RunGraphEdge[]>;
  indegree: Map<string, number>;
} {
  const ids = new Set(nodes.map((node) => node.id));
  const out = new Map<string, RunGraphEdge[]>();
  const indegree = new Map<string, number>();
  for (const node of nodes) {
    out.set(node.id, []);
    indegree.set(node.id, 0);
  }
  for (const edge of edges) {
    if (!edge.from || !edge.to || !ids.has(edge.from) || !ids.has(edge.to)) continue;
    out.get(edge.from)?.push(edge);
    indegree.set(edge.to, (indegree.get(edge.to) ?? 0) + 1);
  }
  return { out, indegree };
}

// 分层用 Kahn 拓扑排序：一条边 from→to 表示 to 依赖 from，所以 to 至少是
// from 的下一层。环里的节点拿不到拓扑序，退化为「所有已知前驱的下一层」，
// 不为了画图把整张图算崩。
function assignLevels(nodes: RunGraphNode[], edges: RunGraphEdge[]): Map<string, number> {
  const { out, indegree } = outgoingByNode(nodes, edges);
  const levels = new Map<string, number>();
  const pending = new Map(indegree);
  const queue: string[] = [];
  for (const node of nodes) {
    if ((indegree.get(node.id) ?? 0) === 0) {
      levels.set(node.id, 0);
      queue.push(node.id);
    }
  }
  for (let head = 0; head < queue.length; head += 1) {
    const id = queue[head];
    for (const edge of out.get(id) ?? []) {
      const to = edge.to as string;
      levels.set(to, Math.max(levels.get(to) ?? 0, (levels.get(id) ?? 0) + 1));
      const next = (pending.get(to) ?? 1) - 1;
      pending.set(to, next);
      if (next === 0) queue.push(to);
    }
  }
  for (const node of nodes) {
    if (levels.has(node.id)) continue;
    let level = 0;
    for (const edge of edges) {
      if (edge.to === node.id) level = Math.max(level, (levels.get(edge.from ?? "") ?? 0) + 1);
    }
    levels.set(node.id, level);
  }
  return levels;
}

export function buildRunGraphLayout(graph: RunGraphSnapshot): RunGraphLayout {
  const nodes = (graph?.nodes ?? []).filter((node): node is RunGraphNode => Boolean(node?.id));
  const nodeIDs = new Set(nodes.map((node) => node.id));
  const edges = (graph?.edges ?? []).filter(
    (edge): edge is RunGraphEdge & { from: string; to: string } =>
      Boolean(edge?.from && edge?.to && nodeIDs.has(edge.from) && nodeIDs.has(edge.to)),
  );
  if (nodes.length === 0) {
    return { nodes: [], edges: [], levels: [], width: 0, height: 0, maxParallel: 0 };
  }

  const levelsByID = assignLevels(nodes, edges);
  const highest = Math.max(...nodes.map((node) => levelsByID.get(node.id) ?? 0));
  const levels: PositionedRunNode[][] = Array.from({ length: highest + 1 }, () => []);
  // 保持快照里的节点顺序，同一层内按出现顺序排列，位置才稳定（不随刷新跳动）。
  for (const node of nodes) {
    const level = levelsByID.get(node.id) ?? 0;
    const row = levels[level].length;
    levels[level].push({
      ...node,
      level,
      row,
      x: PAD + level * (RUN_NODE_WIDTH + H_GAP),
      y: PAD + row * (RUN_NODE_HEIGHT + V_GAP),
    });
  }

  const positioned = new Map(levels.flat().map((node) => [node.id, node]));
  const positionedEdges: PositionedRunEdge[] = [];
  for (const edge of edges) {
    const from = positioned.get(edge.from);
    const to = positioned.get(edge.to);
    if (!from || !to) continue;
    positionedEdges.push({
      from: edge.from,
      to: edge.to,
      route: edge.route,
      x1: from.x + RUN_NODE_WIDTH,
      y1: from.y + RUN_NODE_HEIGHT / 2,
      x2: to.x,
      y2: to.y + RUN_NODE_HEIGHT / 2,
    });
  }

  const tallest = Math.max(...levels.map((column) => column.length));
  return {
    nodes: levels.flat(),
    edges: positionedEdges,
    levels,
    width: PAD * 2 + (highest + 1) * RUN_NODE_WIDTH + highest * H_GAP,
    height: PAD * 2 + tallest * RUN_NODE_HEIGHT + (tallest - 1) * V_GAP,
    maxParallel: Math.max(1, ...levels.map((column) => column.length)),
  };
}

// 这一轮整体状态。按「人需要先看到什么」排序：等人 > 还在跑 > 失败 > 成功 >
// 其它。只成功了一部分不算成功；但一条分支失败、别的分支还在跑时先显示
// running，等整轮落定再报失败，避免中途刷红。
export function runAggregateStatus(
  graph: RunGraphSnapshot,
  nodeStates: Record<string, string> | null | undefined,
  nodeRuns: NodeRunPayload[],
): string {
  const statuses = nodeRunStatuses(graph, nodeStates, nodeRuns).map((row) => row.status);
  if (statuses.length === 0) return "pending";
  const set = new Set(statuses);
  if (set.has("waiting_user")) return "waiting_user";
  if (set.has("running")) return "running";
  if (set.has("fail") || set.has("cancelled") || set.has("rejected")) return "fail";
  if (statuses.every((status) => status === "success" || status === "approved" || status === "skipped")) {
    return "success";
  }
  return "pending";
}

function laterNodeRun(a: NodeRunPayload, b: NodeRunPayload): NodeRunPayload {
  const rank = (row: NodeRunPayload) => [
    row.iteration ?? 0,
    row.attempt ?? 1,
    Date.parse(row.finished_at ?? row.started_at ?? "") || 0,
  ];
  const left = rank(a);
  const right = rank(b);
  for (let i = 0; i < left.length; i += 1) {
    if (left[i] !== right[i]) return left[i] > right[i] ? a : b;
  }
  return a;
}

export function latestNodeRun(nodeRuns: NodeRunPayload[], nodeID: string): NodeRunPayload | null {
  let latest: NodeRunPayload | null = null;
  for (const row of nodeRuns) {
    if (row.node_id !== nodeID) continue;
    latest = latest ? laterNodeRun(latest, row) : row;
  }
  return latest;
}

export function nodeRunStatus(
  nodeID: string,
  nodeStates: Record<string, string> | null | undefined,
  nodeRuns: NodeRunPayload[],
): string {
  const state = nodeStates?.[nodeID];
  if (state) return state;
  return latestNodeRun(nodeRuns, nodeID)?.status || "pending";
}

export function nodeRunStatuses(
  graph: RunGraphSnapshot,
  nodeStates: Record<string, string> | null | undefined,
  nodeRuns: NodeRunPayload[],
): Array<{ nodeID: string; status: string }> {
  const seen = new Set<string>();
  const out: Array<{ nodeID: string; status: string }> = [];
  for (const node of graph?.nodes ?? []) {
    if (!node?.id || seen.has(node.id)) continue;
    seen.add(node.id);
    out.push({ nodeID: node.id, status: nodeRunStatus(node.id, nodeStates, nodeRuns) });
  }
  for (const row of nodeRuns) {
    if (seen.has(row.node_id)) continue;
    seen.add(row.node_id);
    out.push({ nodeID: row.node_id, status: row.status || "pending" });
  }
  return out;
}

export function runDoneCount(
  graph: RunGraphSnapshot,
  nodeStates: Record<string, string> | null | undefined,
  nodeRuns: NodeRunPayload[],
): { done: number; total: number } {
  const statuses = nodeRunStatuses(graph, nodeStates, nodeRuns).map((row) => row.status);
  const done = statuses.filter((status) =>
    status === "success" || status === "approved" || status === "skipped",
  ).length;
  return { done, total: statuses.length };
}

// 版本标签只保留人能读的部分："wf2:v1" → "v1"。临时生成的运行没有版本号，
// 来源标签已经说明它是临时工作流。
export function runVersionLabel(version: string | undefined): string {
  const raw = (version ?? "").trim();
  if (!raw || raw.startsWith("adhoc:")) return "";
  const suffix = raw.slice(raw.lastIndexOf(":") + 1);
  return /^v\d+$/.test(suffix) ? suffix : raw;
}

// 一轮的耗时：优先用节点执行行的首尾（真实执行区间），没有执行行时退回
// Run 快照的创建/更新时间。任何一端缺失或倒挂都返回 null，不编数字。
export function runDurationMs(
  run: Pick<WorkflowRunPayload, "created_at" | "updated_at">,
  nodeRuns: NodeRunPayload[],
): number | null {
  let start = Number.POSITIVE_INFINITY;
  let end = Number.NEGATIVE_INFINITY;
  for (const row of nodeRuns) {
    const rowStart = Date.parse(row.started_at ?? "");
    const rowEnd = Date.parse(row.finished_at ?? "");
    if (Number.isFinite(rowStart)) start = Math.min(start, rowStart);
    if (Number.isFinite(rowEnd)) end = Math.max(end, rowEnd);
  }
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) {
    return null;
  }
  return end - start;
}