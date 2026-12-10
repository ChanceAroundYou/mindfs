// 画布冻结（run 模式）的行为与契约测试：
//   1. flowGraph 的锁补丁是纯函数，直接驱动验证「不重建、只补状态」。
//   2. 主画布 / Loop 子画布 / inspector 的锁定门禁按仓库惯例用 source contract
//      钉住（组件渲染需要 DOM，node 环境只做结构断言）。
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "vitest";
import { flowEdges, flowNodes, patchFlowEdgeLock, patchFlowNodeLock } from "../src/components/task/workflowAuthoring/flowGraph.ts";

const root = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

const graph = {
  nodes: [
    { id: "a", kind: "agent", params: {} },
    { id: "b", kind: "agent", params: {} },
  ],
  edges: [{ from: "a", to: "b" }],
};

test("flowNodes/flowEdges 按冻结集合落锁：不可拖/连线/删除，边端点冻结则边不可删", () => {
  const locked = new Set(["a"]);
  const nodes = flowNodes(graph, {}, { lockedNodeIDs: locked });
  assert.equal(nodes[0].draggable, false);
  assert.equal(nodes[0].connectable, false);
  assert.equal(nodes[0].deletable, false);
  assert.equal(nodes[0].data.locked, true);
  assert.equal(nodes[1].draggable, true);
  assert.equal(nodes[1].data.locked, false);
  const edges = flowEdges(graph, { lockedNodeIDs: locked });
  assert.equal(edges[0].deletable, false, "冻结端点的边不可删");
  const unlocked = flowEdges(graph, { lockedNodeIDs: new Set(["b"]) });
  assert.equal(unlocked[0].deletable, false);
});

test("patchFlowNodeLock/patchFlowEdgeLock 只补锁状态，不动位置", () => {
  const [node] = flowNodes(graph, {});
  const moved = { ...node, position: { x: 321, y: 123 } };
  const locked = patchFlowNodeLock(moved, true);
  assert.equal(locked.position.x, 321, "锁定补丁不得重置拖动位置");
  assert.equal(locked.draggable, false);
  assert.equal(locked.deletable, false);
  assert.equal(locked.data.locked, true);
  const unlocked = patchFlowNodeLock(locked, false);
  assert.equal(unlocked.draggable, true);
  assert.equal(unlocked.data.locked, false);
  // 状态没变时返回同一引用，避免无谓渲染。
  assert.equal(patchFlowNodeLock(locked, true), locked);

  const [edge] = flowEdges(graph, {});
  const lockedEdge = patchFlowEdgeLock(edge, true);
  assert.equal(lockedEdge.deletable, false);
  assert.equal(patchFlowEdgeLock(lockedEdge, false).deletable, true);
  assert.equal(patchFlowEdgeLock(lockedEdge, true), lockedEdge);
});

test("主画布：冻结节点不可删、不可连线、批量删除跳过，锁定集合变化走补丁不重建", () => {
  const src = read("src/components/task/WorkflowCanvas.tsx");
  assert.match(src, /lockedNodeIDs\?: ReadonlySet<string>/, "props 暴露冻结集合");
  assert.match(src, /flowNodes\(graph, labels, \{ lockedNodeIDs \}\)/, "初始建图带锁");
  assert.match(src, /patchFlowNodeLock\(n, lockedNodeIDs\?\.has\(n\.id\) \?\? false\)/, "锁定变化只补状态");
  assert.match(src, /patchFlowEdgeLock\(e, Boolean\(lockedNodeIDs && \(lockedNodeIDs\.has\(e\.source\) \|\| lockedNodeIDs\.has\(e\.target\)\)\)\)/);
  assert.match(src, /if \(lockedNodeIDs\?\.has\(selectedId\)\) return/, "删除选中节点先挡冻结");
  assert.match(src, /lockedNodeIDs\.has\(c\.source\) \|\| lockedNodeIDs\.has\(c\.target\)/, "新边端点挡冻结");
  assert.match(src, /deleted\.some\(\(d\) => lockedNodeIDs\.has\(d\.id\)\)/, "键盘/批量删除挡冻结");
  assert.match(src, /lockedNodeIDs=\{lockedNodeIDs\}/, "冻结集合传进 Loop 子画布");
  assert.match(src, /locked=\{lockedNodeIDs\?\.has\(selected\.id\) \?\? false\}/, "inspector 收到只读标记");
});

test("Loop 子画布：容器冻结则内层全部只读，门禁与主画布同构", () => {
  const src = read("src/components/task/workflowAuthoring/WorkflowLoopCanvas.tsx");
  assert.match(src, /lockedNodeIDs\?: ReadonlySet<string>/);
  assert.match(src, /lockedNodeIDs\.has\(loop\.id\)/, "容器冻结 ⇒ 内层并入冻结集合");
  assert.match(src, /patchFlowNodeLock\(n, lockedSet\?\.has\(n\.id\) \?\? false\)/);
  assert.match(src, /if \(lockedSet\?\.has\(selectedId\)\) return/);
  assert.match(src, /lockedSet\.has\(c\.source\) \|\| lockedSet\.has\(c\.target\)/);
  assert.match(src, /deleted\.some\(\(d\) => lockedSet\.has\(d\.id\)\)/);
  assert.match(src, /data-frozen="true"/, "冻结 inspector 有标记");
});

test("inspector：locked 早返回只读卡片，草稿模式字段原样保留", () => {
  const src = read("src/components/task/WorkflowNodeInspector.tsx");
  assert.match(src, /locked\?: boolean/);
  assert.match(src, /if \(locked\)/);
  assert.match(src, /data-frozen="true"/);
  // 只读分支在主渲染之前：可编辑字段（含测试钉住的 testid）不受影响。
  const lockedAt = src.indexOf("if (locked)");
  const gateAt = src.indexOf('data-testid="workflow-gate-prompt"');
  const notifyAt = src.indexOf('data-testid="workflow-notify-message"');
  assert.ok(lockedAt > 0 && gateAt > lockedAt && notifyAt > lockedAt, "只读分支早于可编辑体");
  assert.ok(src.includes("readOnlyHint"), "只读提示复用现有文案");
});