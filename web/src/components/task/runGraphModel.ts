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

export const RUN_NODE_WIDTH = 168;
export const RUN_NODE_HEIGHT = 44;
const H_GAP = 20;
const V_GAP = 36;
const PAD = 8;

export type PositionedRunNode = RunGraphNode & {
  /** 层号：沿依赖从上往下排，同一层是并列分支。 */
  level: number;
  /** 层内序号，决定横向位置。 */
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
  // 竖向布局：依赖层级从上往下，同层分支横向并列。
  for (const node of nodes) {
    const level = levelsByID.get(node.id) ?? 0;
    const row = levels[level].length;
    levels[level].push({
      ...node,
      level,
      row,
      x: PAD + row * (RUN_NODE_WIDTH + H_GAP),
      y: PAD + level * (RUN_NODE_HEIGHT + V_GAP),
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
      x1: from.x + RUN_NODE_WIDTH / 2,
      y1: from.y + RUN_NODE_HEIGHT,
      x2: to.x + RUN_NODE_WIDTH / 2,
      y2: to.y,
    });
  }

  const widest = Math.max(...levels.map((column) => column.length));
  return {
    nodes: levels.flat(),
    edges: positionedEdges,
    levels,
    width: PAD * 2 + widest * RUN_NODE_WIDTH + (widest - 1) * H_GAP,
    height: PAD * 2 + levels.length * RUN_NODE_HEIGHT + (levels.length - 1) * V_GAP,
    maxParallel: Math.max(1, ...levels.map((column) => column.length)),
  };
}

function laterNodeRun(a: NodeRunPayload, b: NodeRunPayload): NodeRunPayload {
  const rank = (row: NodeRunPayload) => [
    row.iteration ?? 0,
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
    if (row.graph_node_id !== nodeID) continue;
    latest = latest ? laterNodeRun(latest, row) : row;
  }
  return latest;
}

export type NodeSessionHistoryEntry = {
  sessionKey: string;
  switchedAt?: string;
  reason?: string;
};

// 一个节点在这一轮里绑定的会话。节点不拥有会话：多个节点可以复用同一个
// session_key，重试也可能换到另一个会话。按最近一次执行排序并去重。
export function nodeSessionKeys(nodeRuns: NodeRunPayload[], nodeID: string): string[] {
  const rows = nodeRuns
    .filter((row) => row.graph_node_id === nodeID)
    .slice()
    .sort((a, b) => (laterNodeRun(a, b) === a ? -1 : 1));
  const keys = new Set<string>();
  for (const row of rows) {
    for (const raw of [
      row.session_key,
      ...(row.session_history ?? []),
      ...(row.session_switch_history ?? []).map((entry) => entry.session_key),
    ]) {
      const key = raw?.trim();
      if (key) keys.add(key);
    }
  }
  return [...keys];
}

/**
 * 节点详情的会话分区：当前会话只出现一次，其余有效会话归历史。
 * 当前会话取最近一次执行绑定的会话；旧执行/重试换过的会话都进历史。
 */
export function nodeSessionSplit(
  nodeRuns: NodeRunPayload[],
  nodeID: string,
): { current: string | null; history: string[] } {
  const keys = nodeSessionKeys(nodeRuns, nodeID);
  const current = latestNodeRun(nodeRuns, nodeID)?.session_key?.trim() || null;
  return { current, history: keys.filter((key) => key !== current) };
}

/**
 * 历史会话及其最近一次显式切换的时间/原因。当前会话不重复出现在历史里；
 * 没有切换事件的旧执行仍保留会话入口，但不编造时间或原因。
 */
export function nodeSessionHistory(
  nodeRuns: NodeRunPayload[],
  nodeID: string,
): NodeSessionHistoryEntry[] {
  const { history } = nodeSessionSplit(nodeRuns, nodeID);
  const metadata = new Map<string, { switchedAt?: string; reason?: string }>();
  for (const row of nodeRuns) {
    if (row.graph_node_id !== nodeID) continue;
    for (const entry of row.session_switch_history ?? []) {
      const key = entry.session_key?.trim();
      if (!key) continue;
      const prev = metadata.get(key);
      const switchedAt = entry.switched_at?.trim() || prev?.switchedAt;
      const reason = entry.reason?.trim() || prev?.reason;
      metadata.set(key, { switchedAt, reason });
    }
  }
  return history.map((sessionKey) => ({
    sessionKey,
    switchedAt: metadata.get(sessionKey)?.switchedAt,
    reason: metadata.get(sessionKey)?.reason,
  }));
}

/** 取某个会话下最近的一次节点执行（给历史会话回填 agent 等真实执行事实）。 */
export function latestNodeRunForSession(
  nodeRuns: NodeRunPayload[],
  nodeID: string,
  sessionKey: string,
): NodeRunPayload | null {
  let latest: NodeRunPayload | null = null;
  for (const row of nodeRuns) {
    if (row.graph_node_id !== nodeID || (row.session_key ?? "").trim() !== sessionKey) continue;
    latest = latest ? laterNodeRun(latest, row) : row;
  }
  return latest;
}

// 同一个会话被这一轮里的哪些节点共用（按传入节点顺序）。用来在节点详情里
// 说明「这个会话不只属于当前节点」，避免把会话误当成节点私有。
export function nodesSharingSession(
  nodeRuns: NodeRunPayload[],
  nodeIDs: string[],
  sessionKey: string,
): string[] {
  return nodeIDs.filter((nodeID) => nodeSessionKeys(nodeRuns, nodeID).includes(sessionKey));
}

export function nodeRunStatus(
  nodeID: string,
  nodeStates: Record<string, string> | null | undefined,
  nodeRuns: NodeRunPayload[],
): string {
  // 行是执行事实，优先于 node_states 投影：投影只在 Run 级转换时写，会落后一行。
  // 与后端 effectiveNodeStatus 同一口径。
  const status = latestNodeRun(nodeRuns, nodeID)?.status;
  if (status) return status;
  const state = nodeStates?.[nodeID];
  if (state) return state;
  return "pending";
}

// 「这个节点还没跑过」只对真正未开始的节点成立。快照里的 cancelled/unknown
// 是这一轮留下的证据（例如服务重启后结果没落定），不能读成没开始。
export function nodeShowsNotRunYet(status: string, runCount: number): boolean {
  if (runCount > 0) return false;
  return status === "pending" || status === "queued";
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
    if (seen.has(row.graph_node_id)) continue;
    seen.add(row.graph_node_id);
    out.push({ nodeID: row.graph_node_id, status: row.status || "pending" });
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

// 内置单节点 Workflow 是普通执行的实现细节：名称、版本号、单节点图层级与每轮
// 新副本都不该进入用户界面。id 与版本前缀都由后端常量钉死，不从名字猜。
export const BUILTIN_WORKFLOW_ID = "wf-builtin-single-agent";

export function isBuiltinWorkflowRun(
  run: Pick<WorkflowRunPayload, "workflow_id" | "version">,
): boolean {
  const id = (run.workflow_id ?? "").trim();
  if (id === BUILTIN_WORKFLOW_ID) return true;
  const version = (run.version ?? "").trim();
  return version === BUILTIN_WORKFLOW_ID || version.startsWith(`${BUILTIN_WORKFLOW_ID}:`);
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