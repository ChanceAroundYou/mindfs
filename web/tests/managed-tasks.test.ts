import { describe, expect, it } from "vitest";
import { managedTasks } from "../src/components/task/managedTasks";
import type { Workspace } from "../src/services/task/projectWorkspace";
import type { KanbanTask } from "../src/shared/taskTypes";

function task(id: string, fields: Partial<KanbanTask> = {}): KanbanTask {
  return { id, root_id: "root", status: "pending", task_template_id: "", task_template_name: "", created_at: "", updated_at: "", ...fields };
}
function pilot(task_id: string, eligible = true): NonNullable<Workspace["pilots"]>[number] {
  return { task_id, eligible, expires_at: "" };
}

describe("managedTasks", () => {
  it("joins old pilot rows and new task flags without leaking other roots or nodes", () => {
    const local = task("local", { project_managed: true });
    const old = task("old", { _nodeId: "node" });
    const tasks = [task("old", { _nodeId: "other" }), local, old, old,
      task("foreign", { _nodeId: "other", project_managed: true }),
      task("wrong-root", { root_id: "else", project_managed: true }),
      task("archived", { archived_at: "today", project_managed: true }), task("unmanaged")];
    expect(managedTasks("root", "node", tasks, [pilot("old"), pilot("old"), pilot("missing"), pilot("foreign")]))
      .toEqual([{ task: local, needsAttention: false }, { task: old, needsAttention: false }]);
    expect(managedTasks("root", "", tasks, [pilot("old")])).toEqual([]);
  });

  it("keeps unavailable management separate from the real task status", () => {
    const running = task("run", { status: "running", project_managed: true });
    const pending = task("wait", { project_managed: true });
    const result = managedTasks("root", "node", [pending, running], [pilot("run", false), pilot("run"), pilot("wait")]);
    expect(result).toEqual([{ task: running, needsAttention: true }, { task: pending, needsAttention: false }]);
    expect(running.status).toBe("running");
    expect(managedTasks("root", "node", [running], undefined)).toEqual([{ task: running, needsAttention: false }]);
  });

  it("orders asks, actual problems, running, pending and completed while preserving each group's order", () => {
    const tasks = [
      task("pending-a", { project_managed: true }),
      task("done", { project_managed: true, status: "success" }),
      task("running-a", { project_managed: true, status: "running" }),
      task("error-a", { project_managed: true, last_error: "failed" }),
      task("ask-a", { project_managed: true, pending_asks: [{ id: "ask", source: "session" }] }),
      task("pending-b", { project_managed: true }),
      task("error-b", { project_managed: true, router_alert: { kind: "turn_stalled" } }),
      task("running-b", { project_managed: true, status: "running" }),
      task("ask-b", { project_managed: true, router_ask: { question: "?" } }),
      task("cancelled", { project_managed: true, status: "cancelled", last_error: "past failure" }),
    ];
    expect(managedTasks("root", "node", tasks, []).map(({ task }) => task.id)).toEqual([
      "ask-a", "ask-b", "error-a", "error-b", "running-a", "running-b", "pending-a", "pending-b", "done", "cancelled",
    ]);
  });
});
