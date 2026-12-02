import assert from "node:assert/strict";
import { test } from "vitest";
import {
  buildRunGraphLayout,
  nodeRunStatus,
  runAggregateStatus,
  runDoneCount,
  runDurationMs,
  runVersionLabel,
} from "../src/components/task/runGraphModel.ts";

// 运行记录不是线性的：graph 里的菱形依赖必须落成三层，中间两条分支同层
// （= 可以并行），而不是被平铺成一条线。
test("buildRunGraphLayout lays a diamond into parallel levels", () => {
  const layout = buildRunGraphLayout({
    nodes: [
      { id: "a", name: "分析", kind: "agent" },
      { id: "b", name: "实现", kind: "agent" },
      { id: "c", name: "验证", kind: "agent" },
      { id: "d", name: "汇总", kind: "notify" },
    ],
    edges: [
      { from: "a", to: "b" },
      { from: "a", to: "c" },
      { from: "b", to: "d" },
      { from: "c", to: "d" },
    ],
  });

  assert.equal(layout.levels.length, 3, "diamond must be three levels");
  assert.deepEqual(layout.levels.map((column) => column.map((node) => node.id)), [
    ["a"],
    ["b", "c"],
    ["d"],
  ]);
  assert.equal(layout.maxParallel, 2, "the middle layer runs two branches in parallel");
  assert.equal(layout.edges.length, 4, "every dependency keeps a positioned edge");
  assert.ok(layout.width > 0 && layout.height > 0);
  // 同层节点在同一列、不同行；下一层在同一行，坐标由依赖深度决定。
  const byID = new Map(layout.nodes.map((node) => [node.id, node]));
  assert.equal(byID.get("b")!.x, byID.get("c")!.x);
  assert.notEqual(byID.get("b")!.y, byID.get("c")!.y);
  assert.ok(byID.get("d")!.x > byID.get("b")!.x);
});

test("buildRunGraphLayout tolerates cycles and dangling edges", () => {
  const layout = buildRunGraphLayout({
    nodes: [{ id: "a" }, { id: "b" }],
    edges: [
      { from: "a", to: "b" },
      { from: "b", to: "a" },
      { from: "ghost", to: "a" },
    ],
  });
  assert.deepEqual(layout.nodes.map((node) => node.id).sort(), ["a", "b"]);
  assert.equal(layout.edges.length, 2, "dangling edges are dropped, cycle edges kept");
});

test("nodeRunStatus prefers run snapshot state, then the latest iteration", () => {
  const runs = [
    { id: "1", run_id: "r", node_id: "a", attempt: 1, iteration: 1, status: "fail" },
    { id: "2", run_id: "r", node_id: "a", attempt: 1, iteration: 2, status: "success" },
  ];
  assert.equal(nodeRunStatus("a", { a: "running" }, runs), "running", "snapshot state wins");
  assert.equal(nodeRunStatus("a", null, runs), "success", "latest iteration wins");
  assert.equal(nodeRunStatus("missing", null, runs), "pending");
});

test("runAggregateStatus reports what a human should see first", () => {
  const graph = { nodes: [{ id: "a" }, { id: "b" }], edges: [] };
  assert.equal(runAggregateStatus(graph, { a: "waiting_user", b: "running" }, []), "waiting_user");
  assert.equal(runAggregateStatus(graph, { a: "running", b: "fail" }, []), "running");
  assert.equal(runAggregateStatus(graph, { a: "fail", b: "pending" }, []), "fail");
  assert.equal(runAggregateStatus(graph, { a: "success", b: "pending" }, []), "pending", "partial success is not success");
  assert.equal(runAggregateStatus(graph, { a: "success", b: "skipped" }, []), "success");
});

test("runDoneCount and runDurationMs only report real evidence", () => {
  const graph = { nodes: [{ id: "a" }, { id: "b" }], edges: [] };
  assert.deepEqual(runDoneCount(graph, { a: "success", b: "running" }, []), { done: 1, total: 2 });
  assert.equal(
    runDurationMs(
      { created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:01:00Z" },
      [
        { id: "1", run_id: "r", node_id: "a", attempt: 1, status: "success", started_at: "2026-01-01T00:00:10Z", finished_at: "2026-01-01T00:00:40Z" },
        { id: "2", run_id: "r", node_id: "b", attempt: 1, status: "success", started_at: "2026-01-01T00:00:20Z", finished_at: "2026-01-01T00:00:50Z" },
      ],
    ),
    40_000,
    "execution window is min(start)..max(finish)",
  );
  assert.equal(runDurationMs({}, []), null, "no evidence, no number");
});

test("runVersionLabel keeps the readable revision only", () => {
  assert.equal(runVersionLabel("workflow-mesh:v3"), "v3");
  assert.equal(runVersionLabel("adhoc:9f8e"), "");
  assert.equal(runVersionLabel(""), "");
});