import assert from "node:assert/strict";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider, translateNow } from "../src/i18n/index.tsx";
import { RunGroupView } from "../src/components/task/RunGroupView.tsx";
import { NodeDetail } from "../src/components/task/NodeDetail.tsx";
import { isBuiltinWorkflowRun } from "../src/components/task/runGraphModel.ts";

function renderGroup(group, extra = {}) {
  return renderToString(
    React.createElement(I18nProvider, null, React.createElement(RunGroupView, { group, ...extra })),
  );
}

// S9：内置单节点执行流程只是实现细节，普通任务不展示内置 Workflow 名称、
// 自动生成的版本号、单节点流程层级；状态与真实会话/输出仍然可见。
test("builtin single-agent run hides workflow identity and the one-node graph layer", () => {
  assert.equal(isBuiltinWorkflowRun({ workflow_id: "wf-builtin-single-agent" }), true);
  assert.equal(isBuiltinWorkflowRun({ version: "wf-builtin-single-agent:auto-7" }), true);
  assert.equal(isBuiltinWorkflowRun({ workflow_id: "wf-custom", version: "wf-custom:v1" }), false);

  const html = renderGroup(
    {
      run: {
        id: "run-builtin",
        status: "running",
        task_id: "task-plain",
        workflow_id: "wf-builtin-single-agent",
        workflow_name: "普通对话",
        version: "wf-builtin-single-agent:auto-7",
        revision: 1,
        graph: { nodes: [{ id: "agent", name: "普通对话", kind: "agent" }], edges: [] },
        node_states: { agent: "running" },
      },
      nodeRuns: [
        {
          id: "nr-builtin",
          runflow_id: "run-builtin",
          graph_node_id: "agent",
          status: "running",
          session_key: "sess-builtin",
          agent: "claude",
          model: "sonnet",
          output: "完成普通任务",
          started_at: "2026-01-01T00:00:00Z",
        },
      ],
      nodeNames: { agent: "普通对话" },
      nodeKinds: { agent: "agent" },
      round: 1,
    },
    { expanded: true },
  );

  assert.match(html, /data-builtin="true"/, "builtin run is marked for simple presentation");
  assert.match(
    html,
    new RegExp(translateNow("task.runView.roundStatus.running")),
    "round status stays visible",
  );
  assert.doesNotMatch(html, /data-testid="run-workflow-name"/, "no builtin workflow name");
  assert.doesNotMatch(html, /wf-builtin-single-agent/, "no internal workflow id/version");
  assert.doesNotMatch(html, /普通对话/, "no single-node title in the flat ordinary-task view");
  assert.doesNotMatch(html, /\d+\/\d+/, "no 1/1 node progress noise");
  assert.match(html, /data-testid="run-graph"[^>]*data-flat="true"/, "single node flattens the graph layer");
  assert.match(html, /data-testid="node-current-session"/);
  assert.match(html, /data-testid="run-graph-session-sess-builtin"/);
  assert.match(html, /完成普通任务/, "real node output remains available");
});

// B12：节点详情把当前会话与历史会话分区展示，当前会话不会重复出现在历史里。
test("node detail separates the current session from earlier sessions", () => {
  const nodeRuns = [
    {
      id: "nr-old",
      runflow_id: "run-sessions",
      graph_node_id: "a",
      status: "success",
      session_key: "sess-old",
      agent: "claude",
      output: "旧输出",
      started_at: "2026-01-01T00:00:00Z",
      finished_at: "2026-01-01T00:01:00Z",
    },
    {
      id: "nr-current",
      runflow_id: "run-sessions",
      graph_node_id: "a",
      status: "success",
      session_key: "sess-current",
      session_switch_history: [
        { session_key: "sess-old", switched_at: "2026-01-01T00:02:00Z", reason: "原会话不可用" },
      ],
      agent: "codex",
      model: "gpt-5",
      output: "当前输出",
      worktree_path: "/tmp/worktree/a",
      worktree_branch: "feat/a",
      started_at: "2026-01-01T00:02:00Z",
      finished_at: "2026-01-01T00:03:00Z",
    },
  ];
  const html = renderToString(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(NodeDetail, {
        node: { id: "a", name: "分析" },
        nodeLabel: (id: string) => id,
        status: "success",
        nodeRuns,
        nodeIDs: ["a"],
        isGate: false,
        onOpenSession: () => {},
        onSessionOperation: async () => {},
      }),
    ),
  );

  const currentAt = html.indexOf('data-testid="node-current-session"');
  const historyAt = html.indexOf('data-testid="node-session-history"');
  assert.ok(currentAt >= 0 && historyAt > currentAt, "current and history sections render in order");
  const currentHtml = html.slice(currentAt, historyAt);
  const historyHtml = html.slice(historyAt);
  assert.match(currentHtml, /run-graph-session-sess-current/, "latest execution's session is current");
  assert.doesNotMatch(currentHtml, /run-graph-session-sess-old/, "current section holds only the current session");
  assert.match(historyHtml, /run-graph-session-sess-old/, "earlier session stays accessible");
  assert.match(historyHtml, /2026-01-01T00:02:00Z/, "history carries the switch time");
  assert.match(historyHtml, /原会话不可用/, "history carries the switch reason");
  assert.doesNotMatch(historyHtml, /run-graph-session-sess-current/, "current session is not duplicated in history");
  assert.ok(html.includes(translateNow("task.runView.agent")), "binding shows agent label");
  assert.match(html, /codex/, "binding shows the latest real agent");
  assert.ok(html.includes(translateNow("task.runView.model")), "binding shows model label");
  assert.match(html, /gpt-5/, "binding shows the latest real model");
  assert.match(html, /\/tmp\/worktree\/a/, "real worktree path is shown when present");
  assert.match(html, /当前输出/, "node output shows the latest real output");
  assert.doesNotMatch(html, /旧输出/, "node output does not mix in historic output");
  assert.match(html, /data-testid="unbind-node-session"/, "current session can be unbound");
  assert.match(html, /data-testid="new-node-session"/, "user can start a new session");
  assert.match(html, /data-testid="bind-node-session"/, "user can bind an existing session");
  assert.match(html, /data-testid="restore-node-session-sess-old"/, "historical session can be restored");
});

test("node detail reports an empty history instead of inventing sessions", () => {
  const html = renderToString(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(NodeDetail, {
        node: { id: "a", name: "分析" },
        nodeLabel: (id: string) => id,
        status: "running",
        nodeRuns: [
          {
            id: "nr-one",
            runflow_id: "run-one-session",
            graph_node_id: "a",
            status: "running",
            session_key: "sess-only",
            started_at: "2026-01-01T00:00:00Z",
          },
        ],
        nodeIDs: ["a"],
        isGate: false,
        onOpenSession: () => {},
      }),
    ),
  );
  const historyAt = html.indexOf('data-testid="node-session-history"');
  assert.ok(historyAt >= 0);
  assert.match(html.slice(historyAt), new RegExp(translateNow("task.runView.noSessionHistory")));
});
