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
// 自动生成的版本号、单节点流程层级；保留状态与会话入口。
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
  assert.doesNotMatch(html, /完成普通任务|node-detail-output/);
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
  assert.ok(currentAt >= 0);
  assert.match(html, /run-graph-session-sess-current/);
  assert.doesNotMatch(html, /node-session-reason|sess-old|<input|<textarea/);
  assert.match(html, /codex/);
  assert.match(html, /gpt-5/);
  assert.match(html, /\/tmp\/worktree\/a/, "real worktree path is shown when present");
  assert.doesNotMatch(html, /当前输出|旧输出|node-detail-output|unbind-node-session/);
  assert.match(html, /node-session-history.*aria-expanded="false"/);
  assert.doesNotMatch(html, /new-node-session/);
  assert.match(html, /bind-node-session" aria-expanded="false"[^>]*color:var\(--text-color\)/);
});

test("node detail hides empty history", () => {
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
  assert.doesNotMatch(html, /node-session-history/);
});

test("unbound node exposes a collapsed prompt and has no unbind action", async () => {
  const { NodeSettingsContext } = await import("../src/components/task/NodeSettings.tsx");
  const node = { id: "a", kind: "agent", name: "分析", params: { prompt: "检查结果" } };
  const html = renderToString(React.createElement(I18nProvider, null,
    React.createElement(NodeSettingsContext.Provider, {
      value: { graph: { nodes: [node] }, agents: [], save: async () => {} },
    }, React.createElement(NodeDetail, {
      node, nodeIDs: ["a"], nodeLabel: () => node.name, status: "pending",
      nodeRuns: [{ id: "n", graph_node_id: "a", runflow_id: "r", status: "pending", session_history: ["prior"] }],
      onSessionOperation: async () => {},
    }))));
  assert.match(html, /<details[^>]*>.*检查结果/);
  assert.doesNotMatch(html, /<details[^>]*open|<textarea|<input|prior|new-node-session/);
  assert.doesNotMatch(html, /unbind-node-session/);
  assert.ok(html.indexOf("node-session-history") > html.indexOf("</details>"));
  assert.doesNotMatch(html, /bind-node-session" aria-expanded="false" disabled/);
  assert.ok(html.includes(translateNow("task.runView.bindSession")));
});

test("node card keeps model inside selector, session name outside buttons and prompt last", async () => {
  const { NodeSettingsContext, RunSessionsContext } = await import("../src/components/task/NodeSettings.tsx");
  const node = { id: "a", kind: "agent", name: "Review", params: { agent: "claude", model: "sonnet" } };
  const html = renderToString(React.createElement(I18nProvider, null,
    React.createElement(RunSessionsContext.Provider, { value: { s: { name: "Review notes" } } },
      React.createElement(NodeSettingsContext.Provider, {
        value: { graph: { nodes: [node] }, agents: [{ name: "claude" }], save: async () => {} },
      }, React.createElement(NodeDetail, {
        node, nodeIDs: ["a"], nodeLabel: () => node.name, status: "success",
        nodeRuns: [{ id: "n", graph_node_id: "a", session_key: "s", status: "success" }],
        onSessionOperation: async () => {},
      })))));
  const buttons = html.match(/<button\b.*?<\/button>/gs) ?? [];
  assert.ok(buttons.some(button => button.includes(">sonnet<")));
  assert.ok(html.includes("Review notes"));
  assert.ok(buttons.every(button => !button.includes("Review notes")));
  assert.ok(html.indexOf("<details") > html.indexOf('data-testid="bind-node-session"'));
});

test("expanding choices preserves new session and rotates only the trailing arrow", async () => {
  const { NodeSessionMenu } = await import("../src/components/task/NodeSessionMenu.tsx");
  for (const choosing of [false, true]) {
    const html = renderToString(React.createElement(I18nProvider, null,
      React.createElement(NodeSessionMenu, { choosing, items: [], busy: false })));
    assert.match(html, /new-node-session/);
    assert.doesNotMatch(html, /☷|＋|‹/);
    assert.ok(html.includes(choosing ? "rotate(90deg)" : "rotate(0deg)"));
  }
});

test("current session shows activity time and never repeats in history", async () => {
  const { RunSessionsContext } = await import("../src/components/task/NodeSettings.tsx");
  const html = renderToString(React.createElement(I18nProvider, null,
    React.createElement(RunSessionsContext.Provider, { value: { s: { name: "Current", updated_at: "2026-01-01T10:30:00Z" } } },
      React.createElement(NodeDetail, {
        node: { id: "a", name: "Review" }, nodeIDs: ["a"], nodeLabel: () => "Review", status: "success",
        nodeRuns: [{ graph_node_id: "a", session_key: "s", session_history: ["s", "s"] }],
      }))));
  assert.match(html, /Current.*<time/);
  assert.doesNotMatch(html, /node-session-history/);
});
