import assert from "node:assert/strict";
import { test } from "vitest";
import {
  buildRunGraphLayout,
  nodeRunStatus,
  nodeSessionKeys,
  nodesSharingSession,
  nodeShowsNotRunYet,
  runAggregateStatus,
  runDoneCount,
  runDurationMs,
  runVersionLabel,
} from "../src/components/task/runGraphModel.ts";

// 运行记录不是线性的：graph 里的菱形依赖必须落成三层，中间两条分支同层
// （= 可以并行），而不是被平铺成一条线。布局竖向：依赖在上、后继在下，
// 同层分支横向并列。
test("buildRunGraphLayout lays a diamond into vertical levels", () => {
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
  // 竖向布局：同层节点同 y、不同 x；后继层在更下面。
  const byID = new Map(layout.nodes.map((node) => [node.id, node]));
  assert.equal(byID.get("b")!.y, byID.get("c")!.y);
  assert.notEqual(byID.get("b")!.x, byID.get("c")!.x);
  assert.ok(byID.get("b")!.y > byID.get("a")!.y, "dependent layer sits below its parent");
  assert.ok(byID.get("d")!.y > byID.get("b")!.y);
  // 边从父节点底部连到子节点顶部，竖向弧线不会横穿节点。
  const firstEdge = layout.edges[0];
  assert.ok(firstEdge.y1 < firstEdge.y2);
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

// node_states 是 Run 级投影，只在 Run 转换时写，每次 attempt 都不更新它，所以
// 它会落后一行（#59：投影停在 pending，行已经是 running）。行才是执行事实。
test("nodeRunStatus prefers the latest run row over a stale snapshot state", () => {
  const runs = [
    { id: "1", run_id: "r", node_id: "a", attempt: 1, iteration: 1, status: "fail" },
    { id: "2", run_id: "r", node_id: "a", attempt: 1, iteration: 2, status: "success" },
  ];
  assert.equal(nodeRunStatus("a", { a: "pending" }, runs), "success", "run row outranks the stale projection");
  assert.equal(nodeRunStatus("a", null, runs), "success", "latest iteration wins");
  assert.equal(nodeRunStatus("b", { b: "running" }, runs), "running", "projection fills nodes with no run row");
  assert.equal(nodeRunStatus("missing", null, runs), "pending");
});

test("runAggregateStatus reports what a human should see first", () => {
  const graph = { nodes: [{ id: "a" }, { id: "b" }], edges: [] };
  assert.equal(runAggregateStatus(graph, { a: "waiting_user", b: "running" }, []), "waiting_user");
  assert.equal(runAggregateStatus(graph, { a: "running", b: "fail" }, []), "running");
  assert.equal(runAggregateStatus(graph, { a: "fail", b: "pending" }, []), "fail");
  assert.equal(runAggregateStatus(graph, { a: "fail", b: "unknown" }, []), "fail", "a real failure outranks unknown evidence");
  assert.equal(runAggregateStatus(graph, { a: "success", b: "pending" }, []), "pending", "partial success is not success");
  assert.equal(runAggregateStatus(graph, { a: "success", b: "skipped" }, []), "success");
});

// cancelled / unknown 不是失败：任务可能在新一轮或会话里继续做到完成。
// 把它们报成 fail 会让已完成的任务看起来一团红（#142 的 plan=unknown、
// implement=cancelled 就是这种形状）。
test("runAggregateStatus does not turn cancelled or unknown into failure", () => {
  const graph = { nodes: [{ id: "a" }, { id: "b" }], edges: [] };
  assert.equal(runAggregateStatus(graph, { a: "cancelled", b: "cancelled" }, []), "cancelled");
  assert.equal(runAggregateStatus(graph, { a: "success", b: "cancelled" }, []), "cancelled");
  assert.equal(runAggregateStatus(graph, { a: "unknown", b: "cancelled" }, []), "unknown");
  assert.equal(runAggregateStatus(graph, { a: "success", b: "unknown" }, []), "unknown");
  assert.equal(runAggregateStatus(graph, { a: "unknown", b: "fail" }, []), "fail");
});

// 节点不拥有会话：同一轮里两个节点可以复用同一个 session_key，重试也可能
// 换会话。详情只列会话入口，去重后按最近一次执行排序。
test("nodeSessionKeys dedupes shared sessions and nodesSharingSession finds co-owners", () => {
  const runs = [
    { id: "1", run_id: "r", node_id: "plan", attempt: 1, status: "success", session_key: "s-main", started_at: "2026-01-01T00:00:00Z" },
    { id: "2", run_id: "r", node_id: "implement", attempt: 1, status: "success", session_key: "s-main", started_at: "2026-01-01T00:01:00Z" },
    { id: "3", run_id: "r", node_id: "implement", attempt: 2, status: "success", session_key: "s-retry", started_at: "2026-01-01T00:02:00Z" },
  ];
  assert.deepEqual(nodeSessionKeys(runs, "plan"), ["s-main"]);
  assert.deepEqual(nodeSessionKeys(runs, "implement"), ["s-retry", "s-main"], "latest session first, no duplicates");
  assert.deepEqual(nodesSharingSession(runs, ["plan", "implement"], "s-main"), ["plan", "implement"]);
  assert.deepEqual(nodesSharingSession(runs, ["plan", "implement"], "s-retry"), ["implement"]);
});

test("nodeShowsNotRunYet only covers nodes that really have not started", () => {
  assert.equal(nodeShowsNotRunYet("pending", 0), true);
  assert.equal(nodeShowsNotRunYet("queued", 0), true);
  assert.equal(nodeShowsNotRunYet("pending", 1), false, "a run row means it started");
  assert.equal(nodeShowsNotRunYet("cancelled", 0), false, "cancelled is evidence of a round, not absence of one");
  assert.equal(nodeShowsNotRunYet("unknown", 0), false);
  assert.equal(nodeShowsNotRunYet("success", 0), false);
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