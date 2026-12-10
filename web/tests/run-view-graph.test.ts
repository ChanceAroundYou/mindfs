import assert from "node:assert/strict";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider, translateNow } from "../src/i18n/index.tsx";
import { RunGroupView } from "../src/components/task/RunGroupView.tsx";
import { isRunGroupExpanded } from "../src/components/task/runTimelineModel.ts";

function renderGroup(group, extra = {}) {
  return renderToString(
    React.createElement(I18nProvider, null, React.createElement(RunGroupView, { group, ...extra })),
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

// 用户能直接看到「用了哪个工作流」；默认（也是唯一）视图是节点级执行图，
// 时间线只在旧运行没有图快照时兜底。
test("run group shows workflow identity and the node-level execution graph", () => {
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
  assert.doesNotMatch(
    html,
    new RegExp(translateNow("task.runView.source.published")),
    "nearly every round is published; the chip repeated on every round is noise",
  );
  assert.ok(
    html.includes(translateNow("task.runView.roundStatus.running")),
    "round status must be visible and round-scoped",
  );
  assert.ok(
    html.includes(translateNow("task.runView.summary", { done: 2, total: 4 })),
    "progress must be visible",
  );
  assert.ok(html.includes(translateNow("task.runView.parallel", { n: 2 })), "parallel width must be visible");
  assert.match(html, /data-testid="run-graph"/, "graph is the run view");
  assert.match(html, /data-testid="run-graph-node-b"/, "both parallel branches must be drawn");
  assert.match(html, /data-testid="run-graph-node-c"/, "both parallel branches must be drawn");
  assert.doesNotMatch(html, /data-testid="run-timeline"/, "timeline is not rendered when a snapshot exists");
  assert.doesNotMatch(html, /run-view-tab/, "no view switcher: the graph is the only run view");
  assert.ok(
    html.includes(translateNow("task.runView.selectNode")),
    "node detail is collapsed until the user picks a node",
  );
});

// 图限制最大高度并在内部滚动，不把任务详情页顶长。
test("the execution graph caps its height and scrolls internally", () => {
  const html = renderGroup({
    run: {
      id: "run-scroll",
      task_id: "task-1",
      graph: diamondGraph,
      node_states: { a: "success" },
      created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-01T00:00:20Z",
    },
    nodeRuns,
    nodeNames: {},
    nodeKinds: {},
    round: 1,
  });
  assert.match(html, /data-testid="run-graph-scroll"/);
  assert.match(html, /max-height:320px/);
  assert.match(html, /overflow:auto/);
});

// #142 的形状：任务已完成，但最后一轮的节点是 plan=unknown（服务重启时
// 结果没落定）、implement=cancelled（这一轮没继续）。这不能读成任务失败，
// 也不能让节点状态把表头染红。
test("a completed task with an interrupted round is not reported as a failure", () => {
  const html = renderGroup(
    {
      run: {
        id: "run-142",
        task_id: "task-142",
        version: "workflow-new-feature:v4",
        revision: 4,
        graph: {
          nodes: [
            { id: "plan", name: "方案", kind: "agent" },
            { id: "implement", name: "实现", kind: "agent" },
          ],
          edges: [{ from: "plan", to: "implement" }],
        },
        node_states: { plan: "unknown", implement: "cancelled" },
        created_at: "2026-11-29T15:00:00Z",
        updated_at: "2026-11-29T15:40:00Z",
      },
      nodeRuns: [
        {
          id: "nr-plan",
          run_id: "run-142",
          node_id: "plan",
          attempt: 1,
          status: "unknown",
          session_key: "s-main",
          output: { reason: "startup_ambiguous_side_effect" },
        },
      ],
      nodeNames: { plan: "方案", implement: "实现" },
      nodeKinds: { plan: "agent", implement: "agent" },
      round: 1,
    },
    { taskStatus: "success", isLatest: true },
  );

  assert.ok(
    html.includes(translateNow("task.runView.roundStatus.unknown")),
    "an unrecorded result is labelled round-scoped, not as task failure",
  );
  assert.doesNotMatch(html, new RegExp(translateNow("task.runView.roundStatus.fail")));
  assert.ok(
    html.includes(translateNow("task.runView.taskDoneRoundUnfinished")),
    "the completed task must be paired with the unfinished round so the two do not look contradictory",
  );
  assert.ok(
    html.includes(translateNow("task.runTimeline.status.unknown")),
    "the node keeps its honest state",
  );
  assert.ok(
    html.includes(translateNow("task.status.cancelled")),
    "a cancelled node reads as cancelled, not failed",
  );
  assert.match(html, /data-status="unknown"/);
  assert.match(html, /data-status="cancelled"/);
  assert.doesNotMatch(html, /data-status="fail"/);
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
  assert.doesNotMatch(
    html,
    new RegExp(translateNow("task.runView.source.published")),
    "the version id already means published; no chip needed",
  );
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
  assert.doesNotMatch(html, /data-testid="run-graph"/, "no graph snapshot, no graph");
  assert.doesNotMatch(html, /run-view-tab/, "no view switcher");
  assert.match(html, /data-testid="run-timeline"/, "timeline is the only available view");
});

test("run group is expanded by default", () => {
  const html = renderGroup({
    run: {
      id: "run-default",
      task_id: "task-1",
      graph: diamondGraph,
      node_states: { a: "success" },
      created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-01T00:00:20Z",
    },
    nodeRuns,
    nodeNames: {},
    nodeKinds: {},
    round: 1,
  });

  assert.match(html, /aria-expanded="true"/, "standalone rendering stays expanded");
  assert.match(html, /data-testid="run-graph"/, "expanded content is rendered");
});

test("collapsed run group keeps the header and hides its content", () => {
  const html = renderGroup(
    {
      run: {
        id: "run-collapsed",
        task_id: "task-1",
        workflow_name: "并行审查",
        graph: diamondGraph,
        node_states: { a: "success" },
        created_at: "2026-01-01T00:00:00Z",
        updated_at: "2026-01-01T00:00:20Z",
      },
      nodeRuns,
      nodeNames: {},
      nodeKinds: {},
      round: 1,
    },
    { expanded: false, onToggleExpanded: () => {} },
  );

  assert.match(html, /data-testid="run-workflow-name"/, "the workflow header stays visible");
  assert.match(html, /aria-expanded="false"/);
  assert.doesNotMatch(html, /data-testid="run-graph"/, "graph is hidden while collapsed");
  assert.doesNotMatch(html, /data-testid="run-timeline"/, "timeline fallback is hidden too");
  assert.ok(
    html.includes(translateNow("task.runView.summary", { done: 2, total: 4 })),
    "the one-line progress summary is still readable while collapsed",
  );
  assert.doesNotMatch(
    html,
    new RegExp(translateNow("task.runView.parallel", { n: 2 })),
    "parallel width is a structure detail; it belongs to the expanded graph, not the collapsed row",
  );
});

// 收起态的摘要行是逐轮扫读用的：状态已经说明结果，就别再重复「N/N 节点完成」，
// 跨小时的耗时收敛到小时，不再给分钟。
test("collapsed rounds keep the summary line down to outcome and rough duration", () => {
  const html = renderGroup(
    {
      run: {
        id: "run-tight",
        task_id: "task-1",
        version: "workflow-new-feature:v1",
        workflow_name: "新功能开发",
        graph: diamondGraph,
        node_states: { a: "success", b: "success", c: "success", d: "success" },
        created_at: "2026-01-01T00:00:00Z",
        updated_at: "2026-01-01T06:01:00Z",
      },
      nodeRuns: [
        {
          id: "nr-tight",
          run_id: "run-tight",
          node_id: "a",
          attempt: 1,
          status: "success",
          started_at: "2026-01-01T00:00:00Z",
          finished_at: "2026-01-01T06:01:00Z",
        },
      ],
      nodeNames: {},
      nodeKinds: {},
      round: 1,
    },
    { expanded: false, onToggleExpanded: () => {} },
  );

  assert.ok(
    html.includes(translateNow("task.runView.roundStatus.success")),
    "the round outcome stays visible",
  );
  assert.doesNotMatch(
    html,
    new RegExp(translateNow("task.runView.summary", { done: 4, total: 4 })),
    "a finished round must not repeat its own status as a node count",
  );
  assert.ok(
    html.includes(translateNow("task.runTimeline.durationHoursOnly", { h: 6 })),
    "the collapsed row only needs the order of magnitude: 6 小时, not 6 小时 1 分",
  );
  assert.doesNotMatch(
    html,
    new RegExp(translateNow("task.runTimeline.durationHours", { h: 6, m: 1 })),
    "minutes are not worth showing until the round is expanded",
  );
});

test("only the latest run group expands by default, user toggles win", () => {
  assert.equal(isRunGroupExpanded({}, "run-1", "run-2"), false, "older rounds start collapsed");
  assert.equal(isRunGroupExpanded({}, "run-2", "run-2"), true, "the latest round starts expanded");
  assert.equal(isRunGroupExpanded({ "run-1": true }, "run-1", "run-2"), true, "manual expand wins");
  assert.equal(isRunGroupExpanded({ "run-2": false }, "run-2", "run-2"), false, "manual collapse wins");
  assert.equal(isRunGroupExpanded({}, "", ""), false, "no run, nothing expanded");
});

// 展开态只留判断需要的信息：耗时按小时收敛，agent 节点不再每条重复「执行」。
test("expanded rounds collapse long durations and drop the repeated agent kind", () => {
  const html = renderGroup({
    run: {
      id: "run-compact",
      task_id: "task-1",
      graph: {
        nodes: [
          { id: "a", name: "分析", kind: "agent" },
          { id: "d", name: "汇总", kind: "notify" },
        ],
        edges: [{ from: "a", to: "d" }],
      },
      node_states: { a: "success", d: "pending" },
      created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-01T10:00:00Z",
    },
    nodeRuns: [
      {
        id: "nr-a",
        run_id: "run-compact",
        node_id: "a",
        attempt: 1,
        status: "success",
        started_at: "2026-01-01T00:00:00Z",
        finished_at: "2026-01-01T10:00:00Z",
      },
    ],
    nodeNames: { a: "分析", d: "汇总" },
    nodeKinds: { a: "agent", d: "notify" },
    round: 1,
  });

  assert.ok(
    html.includes(translateNow("task.runTimeline.durationHoursOnly", { h: 10 })),
    "a 10-hour round reads as 10 小时, not 600 分 0 秒",
  );
  assert.ok(
    html.includes(translateNow("task.runTimeline.nodeKind.notify")),
    "non-default node kinds stay visible",
  );
  assert.doesNotMatch(
    html,
    new RegExp(translateNow("task.runTimeline.nodeKind.agent")),
    "agent is the default kind; repeating 执行 on every node is noise",
  );
});