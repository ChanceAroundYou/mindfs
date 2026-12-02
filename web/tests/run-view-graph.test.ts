import assert from "node:assert/strict";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider, translateNow } from "../src/i18n/index.tsx";
import { RunGroupView } from "../src/components/task/RunGroupView.tsx";

function renderGroup(group) {
  return renderToString(
    React.createElement(I18nProvider, null, React.createElement(RunGroupView, { group })),
  );
}

const diamondGraph = {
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
};

const nodeRuns = [
  { id: "nr-a", run_id: "run-1", node_id: "a", attempt: 1, status: "success", started_at: "2026-01-01T00:00:00Z", finished_at: "2026-01-01T00:00:10Z" },
  { id: "nr-b", run_id: "run-1", node_id: "b", attempt: 1, status: "running", started_at: "2026-01-01T00:00:10Z" },
  { id: "nr-c", run_id: "run-1", node_id: "c", attempt: 1, status: "success", started_at: "2026-01-01T00:00:10Z", finished_at: "2026-01-01T00:00:20Z" },
];

// 用户能在运行视图里直接看到「用了哪个工作流」，并默认看到 DAG（并行分支同层）。
test("run group shows workflow identity and defaults to the execution graph", () => {
  const html = renderGroup({
    run: {
      id: "run-1",
      task_id: "task-1",
      version: "mesh:v2",
      revision: 1,
      workflow_id: "mesh",
      workflow_name: "并行审查",
      workflow_source: "published",
      graph: diamondGraph,
      node_states: { a: "success", b: "running", c: "success", d: "pending" },
      created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-01T00:00:20Z",
    },
    nodeRuns,
    nodeNames: { a: "分析", b: "实现", c: "验证", d: "汇总" },
    nodeKinds: { a: "agent", b: "agent", c: "agent", d: "notify" },
    round: 1,
  });

  assert.match(html, /并行审查/, "workflow name must be visible");
  assert.match(html, /v2/, "published revision must be visible");
  assert.ok(html.includes(translateNow("task.runView.source.published")), "published source must be visible");
  assert.ok(html.includes(translateNow("task.status.running")), "aggregate status must be visible");
  assert.ok(
    html.includes(translateNow("task.runView.summary", { done: 2, total: 4 })),
    "progress must be visible",
  );
  assert.ok(html.includes(translateNow("task.runView.parallel", { n: 2 })), "parallel width must be visible");
  assert.match(html, /data-testid="run-view-tab-graph"/, "graph tab must exist");
  assert.match(html, /data-testid="run-graph"/, "graph is the default view");
  assert.match(html, /data-testid="run-graph-node-b"/, "both parallel branches must be drawn");
  assert.match(html, /data-testid="run-graph-node-c"/, "both parallel branches must be drawn");
  assert.doesNotMatch(html, /data-testid="run-timeline"/, "timeline is not the default view when a snapshot exists");
});

// 旧 Run 没有版本，也没有图快照：不能编一个工作流名，也不能假装有图；
// 退回时间线，表头给一句「未记录工作流」。
// 旧后端只回 version、不回 workflow_id/name/source：表头仍要能说清用了哪个
// 工作流，不能退化成「未记录」。
test("workflow identity falls back to the version id when the backend does not send meta", () => {
  const html = renderGroup({
    run: {
      id: "run-version-only",
      task_id: "task-1",
      version: "workflow-mesh:v3",
      revision: 1,
      graph: { nodes: [{ id: "a", name: "执行", kind: "agent" }], edges: [] },
      created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-01T00:00:10Z",
    },
    nodeRuns: [],
    nodeNames: { a: "执行" },
    nodeKinds: { a: "agent" },
    round: 1,
  });

  assert.match(html, />mesh</, "workflow id is readable after stripping the generic prefix");
  assert.match(html, /v3/);
  assert.ok(html.includes(translateNow("task.runView.source.published")), "a version id means published");
  assert.doesNotMatch(html, new RegExp(translateNow("task.runView.unknownWorkflow")));
});

test("legacy run without graph falls back to the timeline and says so", () => {
  const html = renderGroup({
    run: {
      id: "run-legacy",
      task_id: "task-1",
      revision: 1,
      graph: { nodes: [], edges: [] },
      created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-01T00:00:10Z",
    },
    nodeRuns: [{ id: "nr-1", run_id: "run-legacy", node_id: "agent-1", attempt: 1, status: "success" }],
    nodeNames: { "agent-1": "执行" },
    nodeKinds: { "agent-1": "agent" },
    round: 1,
  });

  assert.ok(html.includes(translateNow("task.runView.unknownWorkflow")));
  assert.doesNotMatch(html, /data-testid="run-view-tab-graph"/, "no graph snapshot, no graph tab");
  assert.match(html, /data-testid="run-timeline"/, "timeline is the only available view");
});