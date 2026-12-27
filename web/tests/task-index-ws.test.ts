import { expect, it, vi } from "vitest";
import { createRealtimeWsTaskHandlers } from "../src/app/realtimeWsTaskHandlers";

it("keeps row-only WS updates live and out of the complete detail cache", () => {
  const apply = vi.fn();
  const current = { task: { id: "t1", root_id: "r1", status: "pending" }, events: [], _indexOnly: true };
  const context = {
    refs: { currentRootIdRef: { current: "r1" }, currentRootNodeIdRef: { current: "" }, taskDetailsByIdRef: { current: { t1: current } }, workspaceOpenRef: { current: true } },
    actions: { applyTaskDetails: apply, pruneTaskDetails: vi.fn(), refreshTaskWorktree: vi.fn(), refreshWorkspaceBoard: vi.fn(), playNotificationSound: vi.fn() },
    values: { t: (s: string) => s },
  };
  const handlers = createRealtimeWsTaskHandlers(context as never);
  handlers["task.updated"]({}, { root_id: "r1", task: { ...current.task, status: "running" } });
  expect(apply).toHaveBeenCalledWith("r1", [expect.objectContaining({ _indexOnly: true, _liveTask: true, task: expect.objectContaining({ status: "running" }) })], false);
  apply.mockClear();
  handlers["task.updated"]({}, { root_id: "r1", task: current.task, detail: { task: current.task, events: [{ type: "task_created" }] } });
  expect(apply).toHaveBeenCalledWith("r1", [expect.objectContaining({ events: [{ type: "task_created" }] })]);
});
