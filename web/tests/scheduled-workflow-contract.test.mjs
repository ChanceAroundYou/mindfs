// Dependency-free contract for the scheduled workflow dialog/API bindings.
// Runs under `make test-web` / vitest.
import { test } from "vitest";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const read = (rel) => readFileSync(path.join(root, rel), "utf8");

test("legacy and incomplete workflow bindings are not runnable", async () => {
  const { hasRunnableWorkflow } = await import("../src/shared/scheduledTaskTypes.ts");
  assert.equal(typeof hasRunnableWorkflow, "function");
  assert.equal(hasRunnableWorkflow({ workflow_id: "wf", workflow_version_id: "wf:v1" }), true);
  assert.equal(hasRunnableWorkflow({ workflow_id: "wf", workflow_version_id: "" }), false);
  assert.equal(hasRunnableWorkflow({ workflow_id: "", workflow_version_id: "wf:v1" }), false);
  assert.equal(hasRunnableWorkflow({}), false);
  assert.equal(hasRunnableWorkflow({ workflow_id: "  ", workflow_version_id: "wf:v1" }), false);
});

test("API contract requires explicit workflow ids and reads published versions", () => {
  const service = read("src/services/scheduledTasks.ts");
  const input = service.match(/export type ScheduledAgentTaskInput = \{([\s\S]*?)\n\};/);
  assert.ok(input, "ScheduledAgentTaskInput must be exported");
  assert.match(input[1], /workflow_id:\s*string/);
  assert.match(input[1], /workflow_version_id:\s*string/);
  assert.match(service, /\/api\/workflows\/published/);
});

test("a failed RunNow refreshes the task list so persisted last_error is visible", () => {
  const hook = read("src/components/task/useScheduledAgentTaskDialog.ts");
  const run = hook.slice(hook.indexOf("const runNow ="), hook.indexOf("const toggleEnabled ="));
  const catchBlock = run.match(/catch \(err\) \{([\s\S]*?)\n    \}/);
  assert.ok(catchBlock, "runNow must handle dispatch failures");
  assert.match(catchBlock[1], /await loadTasks\(\)/, "failure path must reload the persisted task list");
});

test("every write path preserves the explicit workflow/version pair", () => {
  const hook = read("src/components/task/useScheduledAgentTaskDialog.ts");
  const save = hook.slice(hook.indexOf("const save ="), hook.indexOf("const runNow ="));
  assert.match(save, /workflow_id:\s*form\.workflow_id\.trim\(\)/);
  assert.match(save, /workflow_version_id:\s*form\.workflow_version_id\.trim\(\)/);
  assert.match(save, /hasRunnableWorkflow\(form\)/);
  const toggle = hook.slice(hook.indexOf("const toggleEnabled ="));
  assert.match(toggle, /workflow_id:\s*task\.workflow_id/);
  assert.match(toggle, /workflow_version_id:\s*task\.workflow_version_id/);
  assert.ok((hook.match(/hasRunnableWorkflow\(task\)/g) || []).length >= 2, "run and enable must both guard legacy tasks");
});

test("dialog exposes workflow/version selection and list flags legacy rows", () => {
  const dialog = read("src/components/task/ScheduledAgentTaskDialog.tsx");
  assert.match(dialog, /workflowOptions\.map/);
  assert.match(dialog, /versionOptions\.map/);
  const list = read("src/components/task/ScheduledAgentTaskList.tsx");
  assert.match(list, /hasRunnableWorkflow\(task\)/);
  assert.match(list, /disabled=\{[^}]*hasRunnableWorkflow\(task\)/);
  assert.match(list, /scheduled\.legacyTask/);
  assert.match(list, /scheduled\.runFailed/);
});

test("both workspace locales carry the new scheduled keys", () => {
  const keys = [
    "scheduled.workflow",
    "scheduled.workflowVersion",
    "scheduled.selectWorkflow",
    "scheduled.selectVersion",
    "scheduled.workflowRequired",
    "scheduled.legacyTask",
    "scheduled.legacyCannotRun",
    "scheduled.runFailed",
    "scheduled.workflowVersionsFailed",
    "scheduled.versionUnpublished",
  ];
  for (const locale of ["en-US-workspace.ts", "zh-CN-workspace.ts"]) {
    const text = read(`src/i18n/locales/${locale}`);
    for (const key of keys) {
      assert.match(text, new RegExp(`"${key.replace(/\./g, "\\.")}"\\s*:`), `${locale} missing ${key}`);
    }
  }
});
