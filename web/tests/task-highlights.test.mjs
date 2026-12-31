import assert from "node:assert/strict";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { test } from "vitest";
import { I18nProvider } from "../src/i18n/index.tsx";
import { TaskHighlights, taskHighlights } from "../src/components/task/TaskHighlights.tsx";
import { currentTaskExecutors } from "../src/components/task/taskExecutors.ts";
import { ManagedTaskList } from "../src/components/task/ManagedTaskList.tsx";
import { TaskComposerControls } from "../src/components/task/TaskComposerControls.tsx";

const task = { id: "a", root_id: "root", project_managed: true, task_template_id: "", task_template_name: "", status: "running", created_at: "2026-01-01", updated_at: "2026-01-02", name: "Task A" };
const render = node => renderToStaticMarkup(React.createElement(I18nProvider, null, node));

test("only a pending task shows its pending reason, never a historical error", () => {
  assert.deepEqual(taskHighlights(task), { change: undefined, result: undefined, ask: undefined, blocked: undefined });
  for (const status of ["running", "success", "cancelled"]) {
    const facts = taskHighlights({ ...task, status, pending_reason: "old reason", last_error: "old failure" });
    assert.equal(facts.blocked, undefined);
  }
  assert.equal(taskHighlights({ ...task, status: "pending", pending_reason: "waiting for evidence", last_error: "old failure" }).blocked, "waiting for evidence");
  const html = render(React.createElement(TaskHighlights, { task: { ...task, status: "pending", main_session_key: "old-session", latest_attention: { body: "Changed" }, pending_reason: "Waiting", result_summary: "Result", pending_asks: [{ id: "q", source: "session", questions: [{ question: "Decide?" }] }] }, executors: [], onOpenSession() {} }));
  for (const value of ["Changed", "Waiting", "Result", "Decide?"]) assert.ok(html.includes(value));
  assert.doesNotMatch(html, /old-session|<button/);
  assert.equal(taskHighlights({ ...task, status: "success", router_ask: { question: "stale" } }).ask, undefined);
});

test("only running agents in the current bound run are shown with their own session", () => {
  const row = { id: "node", runflow_id: "current", graph_node_id: "build", status: "running", agent: "codex", model: "model-a", session_key: "current-session" };
  const runs = [
    { id: "old", task_id: "a", revision: 1, runflow_nodes: [{ ...row, id: "old-row", runflow_id: "old", agent: "old-agent" }] },
    { id: "current", task_id: "a", revision: 1, runflow_nodes: [row, { ...row, id: "finished", status: "success", agent: "old-worker" }, { ...row, id: "unbound", session_key: "" }, { ...row, id: "foreign", runflow_id: "old" }] },
  ];
  const executors = currentTaskExecutors(task, "current", runs);
  assert.deepEqual(executors, [{ id: "node", agent: "codex", model: "model-a", sessionKey: "current-session" }]);
  assert.deepEqual(currentTaskExecutors({ ...task, status: "success" }, "current", runs), []);
  assert.deepEqual(currentTaskExecutors(task, "missing", runs), []);
  assert.deepEqual(currentTaskExecutors({ ...task, id: "another" }, "current", runs), []);
  const html = render(React.createElement(TaskHighlights, { task, executors, onOpenSession() {} }));
  assert.match(html, /codex · model-a/);
  assert.doesNotMatch(html, /old-agent|old-worker/);
});

test("workspace prioritizes recent task facts and respects project and node scope", () => {
  const tasks = [ { ...task, latest_attention: { body: "Change A" }, result_summary: "Result A", router_ask: { question: "Question A" } }, { ...task, id: "b", root_id: "elsewhere", result_summary: "Other project" }, { ...task, id: "c", _nodeId: "other", result_summary: "Other node" } ];
  const html = render(React.createElement(ManagedTaskList, { root: "root", node: "node", tasks, onOpenTask() {} }));
  assert.ok(html.indexOf('data-testid="project-change"') < html.indexOf('data-testid="project-result"'));
  assert.ok(html.indexOf('data-testid="project-result"') < html.indexOf('data-testid="project-ask"'));
  assert.match(html, /Change A/); assert.match(html, /Result A/); assert.match(html, /Question A/);
  assert.doesNotMatch(html, /Other project|Other node/);
});

test("workflow controls start collapsed while preserving explicit choices", () => {
  for (const [choice, versionId] of [["empty", ""], ["disabled", ""], ["specified", "flow:v2"]]) {
    const html = render(React.createElement(TaskComposerControls, { choice, versionId, onWorkflowChange() {}, menuPlacement: "top" }));
    assert.match(html, /data-testid="task-advanced-controls"/);
    assert.match(html, /aria-expanded="false"/);
    if (choice !== "empty") assert.match(html, /•/);
  }
});
