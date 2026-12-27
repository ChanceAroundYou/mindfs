import { describe, expect, it, vi } from "vitest";
import { mergeCompleteTaskDetail, mergeTaskIndex, workspaceLiveTask } from "../src/services/task/indexProjection";
import { shouldApplyTaskDetail } from "../src/services/taskDetailOrder";
import type { KanbanTask, TaskDetail } from "../src/services/task/types";

vi.mock("../src/services/net/api", () => ({ protectedJSON: vi.fn() }));
import { protectedJSON } from "../src/services/net/api";
import { fetchTaskIndex } from "../src/services/task/crud";
import { taskScopeNeedsLoad } from "../src/app/useTaskBoardIndex";

const task = (fields: Partial<KanbanTask> = {}) => ({ id: "t1", root_id: "r1", status: "running", updated_at: "2026-12-27T00:00:00Z", ...fields }) as KanbanTask;

describe("task index", () => {
  it("preserves complete events while replacing the task row, including cleared archive state", () => {
    const current = { task: task({ archived_at: "2026-01-01T00:00:00Z" }), events: [{ type: "task_created", payload_json: '{"input":"original"}' }] } as TaskDetail;
    const merged = mergeTaskIndex(task({ status: "success" }), current);
    expect(merged.events).toEqual(current.events);
    expect(merged.task.archived_at).toBeUndefined();
    expect(merged.task.status).toBe("success");
    expect(merged._indexOnly).toBeUndefined();
  });
  it("marks placeholders and lets complete details replace them", () => {
    const indexed = mergeTaskIndex(task());
    expect(indexed._indexOnly).toBe(true);
    const full = { task: task({ status: "pending", updated_at: "2026-01-01T00:00:00Z" }), events: [{ type: "task_created" }] } as TaskDetail;
    const merged = mergeCompleteTaskDetail(full, indexed);
    expect(shouldApplyTaskDetail(indexed, merged)).toBe(true);
    expect(merged.task.status).toBe("running");
    expect(merged.events).toEqual(full.events);
    expect((merged as typeof indexed)._indexOnly).toBeUndefined();
  });
  it("accepts both index and legacy complete responses", async () => {
    vi.mocked(protectedJSON).mockResolvedValueOnce({ projection: "index", items: [task()] });
    expect((await fetchTaskIndex("r1", "node")).tasks).toHaveLength(1);
    expect(String(vi.mocked(protectedJSON).mock.calls.at(-1)?.[0])).toContain("projection=index");
    const detail = { task: task(), events: [{ type: "task_created" }] };
    vi.mocked(protectedJSON).mockResolvedValueOnce({ items: [detail] });
    const legacy = await fetchTaskIndex("r1", "node");
    expect(legacy.tasks).toEqual([detail.task]);
    expect(legacy.details).toEqual([detail]);
  });
  it("does not let an index snapshot replace overview or roll back a live update", () => {
    const snapshot = mergeTaskIndex(task());
    expect(workspaceLiveTask(snapshot)).toBeUndefined();
    const live = { ...snapshot, _liveTask: true, task: task({ status: "success" }) };
    expect(workspaceLiveTask(live)?.status).toBe("success");
    expect(mergeTaskIndex(task({ status: "running" }), live)).toBe(live);
  });
  it("loads only on root or node change, or when entering the board", () => {
    const chat = { root: "r1", node: "n1", board: false };
    expect(taskScopeNeedsLoad(null, chat)).toBe(true);
    expect(taskScopeNeedsLoad(chat, { ...chat })).toBe(false);
    expect(taskScopeNeedsLoad(chat, { ...chat, board: true })).toBe(true);
    expect(taskScopeNeedsLoad({ ...chat, board: true }, chat)).toBe(false);
    expect(taskScopeNeedsLoad(chat, { ...chat, node: "n2" })).toBe(true);
    expect(taskScopeNeedsLoad(chat, { ...chat, root: "r2" })).toBe(true);
  });
});
