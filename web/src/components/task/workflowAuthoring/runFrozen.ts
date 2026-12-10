// 运行中 workflow 的「冻结节点」口径：客户端镜像，服务端仍是权威。
//
// 为什么单独一层：冻结判定要同时看 run 快照（node_states）、本轮 NodeRun 行
// （node_id / loop_path）和图结构（Loop 容器的内层图），是纯派生逻辑；
// 画布、Loop 子画布与 run 编辑器共用同一份，避免各处各写一套。
//
// 规则（与 kanban.WorkflowRun.FrozenNodeIDs + workflowRunFrozenNodes 对齐）：
//   1. run.node_states[id] 存在、非空且不是 "pending" → 冻结；
//   2. 本轮每条 NodeRun 的 node_id 冻结；loop_path（Loop 容器 id）冻结；
//   3. Loop 容器被冻结 → 它内部的所有节点只读（嵌套 Loop 递归展开）。
// 未触发的节点——包括尚未迭代过的 Loop 的内部节点——保持可编辑。

import type { WorkflowRunPayload } from "../../../shared/taskComments";

/** 一条触发标记：NodeRun 行上的节点 id 与它所属的 Loop 容器 id。 */
export type WorkflowRunTriggerMarker = {
  node_id?: string;
  loop_path?: string;
};

type RunGraphNodes = ReadonlyArray<{
  id?: string;
  kind?: string;
  params?: Record<string, unknown>;
}>;

/**
 * 计算本轮 workflow run 中冻结（不可编辑）的节点 id 集合。
 *
 * `runs` 传入本轮的触发标记（通常来自 NodeRun 行的 node_id/loop_path）；
 * 传 null/空数组时只按 node_states 判定。
 */
export function workflowRunFrozenNodeIDs(
  run: WorkflowRunPayload,
  runs: ReadonlyArray<WorkflowRunTriggerMarker> | null | undefined,
): Set<string> {
  const frozen = new Set<string>();
  const states = run.node_states ?? {};
  for (const [id, state] of Object.entries(states)) {
    if (typeof state === "string" && state !== "" && state !== "pending") {
      frozen.add(id);
    }
  }
  for (const marker of runs ?? []) {
    if (!marker) continue;
    if (marker.node_id) frozen.add(marker.node_id);
    if (marker.loop_path) frozen.add(marker.loop_path);
  }
  expandFrozenLoopInteriors(run.graph?.nodes, frozen);
  return frozen;
}

// Loop 容器一旦冻结，它的整次迭代历史都属于它：内部节点（含嵌套 Loop）全部只读，
// 否则删除内层节点会把它的 NodeRun 记录变成孤儿。未触发的 Loop 不展开。
function expandFrozenLoopInteriors(nodes: RunGraphNodes | undefined, frozen: Set<string>): void {
  for (const node of nodes ?? []) {
    if (!node || node.kind !== "loop" || !node.id || !frozen.has(node.id)) continue;
    const inner = node.params?.graph;
    const innerNodes = (inner as { nodes?: RunGraphNodes } | undefined)?.nodes;
    for (const child of innerNodes ?? []) {
      if (child?.id) frozen.add(child.id);
    }
    expandFrozenLoopInteriors(innerNodes, frozen);
  }
}

/**
 * 判定一个节点是否只读。`parentLoopId` 是它所在的 Loop 容器 id：
 * 容器冻结时即使集合没展开到内层 id，内层节点也一律只读。
 */
export function isWorkflowRunNodeFrozen(
  frozenNodeIDs: Set<string>,
  nodeId: string | undefined,
  parentLoopId?: string,
): boolean {
  if (nodeId && frozenNodeIDs.has(nodeId)) return true;
  if (parentLoopId && frozenNodeIDs.has(parentLoopId)) return true;
  return false;
}