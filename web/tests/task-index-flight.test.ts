import { expect, it, vi } from "vitest";
import { beginTaskIndex, invalidateTaskIndex } from "../src/services/task/indexFlight";
import { createRealtimeWsTaskHandlers } from "../src/app/realtimeWsTaskHandlers";

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => { resolve = done; });
  return { promise, resolve };
}
function handlers(root: string) {
  return createRealtimeWsTaskHandlers({
    refs: { currentRootIdRef: { current: root }, currentRootNodeIdRef: { current: "n1" }, taskDetailsByIdRef: { current: {} }, workspaceOpenRef: { current: false } },
    actions: { applyTaskDetails: vi.fn(), pruneTaskDetails: vi.fn(), refreshTaskWorktree: vi.fn(), refreshWorkspaceBoard: vi.fn(), playNotificationSound: vi.fn() },
    values: { t: (s: string) => s },
  } as never);
}

it("preserves WS-created tasks and publishes unaffected rows while an index request is deferred", async () => {
  const root = "flight-create";
  const flight = beginTaskIndex(root, "n1");
  const request = deferred<any>();
  const result = request.promise.then((response) => flight.reconcile(response));
  handlers(root)["task.updated"]({}, { root_id: root, task: { id: "new", root_id: root } });
  request.resolve({ tasks: [{ id: "existing" }] });
  expect(await result).toEqual({ tasks: [{ id: "existing" }], details: undefined, keepIds: ["existing", "new"] });
  flight.close();
});

it("does not revive deleted tasks or replace equal-timestamp WS archive updates", async () => {
  const root = "flight-delete";
  const flight = beginTaskIndex(root, "n1");
  const request = deferred<any>();
  const result = request.promise.then((response) => flight.reconcile(response));
  const ws = handlers(root);
  ws["task.deleted"]({}, { root_id: root, task_id: "removed" });
  ws["task.updated"]({}, { root_id: root, task: { id: "archived", root_id: root, updated_at: "same", archived_at: "now" } });
  request.resolve({ tasks: [{ id: "removed" }, { id: "archived", updated_at: "same" }, { id: "untouched" }] });
  expect(await result).toEqual({ tasks: [{ id: "untouched" }], details: undefined, keepIds: ["untouched", "archived"] });
  flight.close();
});

it("isolates known nodes and stops tracking after a request ends", () => {
  const first = beginTaskIndex("same-root", "n1");
  const second = beginTaskIndex("same-root", "n2");
  invalidateTaskIndex("same-root", "one", true, "n1");
  expect(first.reconcile({ tasks: [{ id: "one" } as any] }).keepIds).toEqual([]);
  expect(second.reconcile({ tasks: [{ id: "one" } as any] }).keepIds).toEqual(["one"]);
  first.close();
  second.close();
  const later = beginTaskIndex("same-root", "n1");
  expect(later.reconcile({ tasks: [{ id: "one" } as any] }).keepIds).toEqual(["one"]);
  later.close();
});
