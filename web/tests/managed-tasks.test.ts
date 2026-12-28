import { describe, expect, it } from "vitest";
import { managedTasks } from "../src/components/task/managedTasks";
import type { KanbanTask } from "../src/shared/taskTypes";
import type { ManagedTasks } from "../src/components/task/managedTasks";

function task(id: string, fields: Partial<KanbanTask> = {}): KanbanTask {
  return { id, root_id: "root", status: "pending", task_template_id: "", task_template_name: "", created_at: "", updated_at: "", ...fields };
}
describe("managedTasks", () => {
  it("shows actual project-managed tasks without leaking other roots, nodes, or archived cards", () => {
    const local = task("local", { project_managed: true });
    const localWithReview = task("old", { _nodeId: "node", project_managed: true, runflow_id: "run-old" });
    const tasks = [task("old", { _nodeId: "other", project_managed: true }), local, localWithReview, localWithReview,
      task("foreign", { _nodeId: "other", project_managed: true }),
      task("wrong-root", { root_id: "else", project_managed: true }),
      task("archived", { archived_at: "today", project_managed: true }), task("unmanaged")];
    const summaries: ManagedTasks = [{ task_id: "old", review: { run_id: "run-old", state: "review_timeout" } }, { task_id: "unmanaged" }];
    expect(managedTasks("root", "node", tasks, summaries)).toEqual([
      { task: local, review: undefined }, { task: localWithReview, review: summaries[0].review },
    ]);
    expect(managedTasks("root", "", tasks, summaries)).toEqual([]);
  });

  it("does not treat a summary entry as management or alter actual task status", () => {
    const running = task("run", { status: "running", project_managed: true });
    const pending = task("wait", { project_managed: true });
    const result = managedTasks("root", "node", [pending, running], [{ task_id: "run" }, { task_id: "wait" }, { task_id: "unmanaged" }]);
    expect(result).toEqual([{ task: running, review: undefined }, { task: pending, review: undefined }]);
    expect(running.status).toBe("running");
    expect(managedTasks("root", "node", [task("unmanaged")], [{ task_id: "unmanaged" }])).toEqual([]);
    expect(managedTasks("root", "node", [running], undefined)).toEqual([{ task: running, review: undefined }]);
  });

  it("keeps neighboring projects under the same root separate", () => {
    const own = task("own", { project_managed: true, project_id: "mine" });
    const other = task("other", { project_managed: true, project_id: "theirs" });
    expect(managedTasks("root", "node", [own, other], [{ task_id: "other" }], "mine"))
      .toEqual([{ task: own, review: undefined }]);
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
