import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { KanbanTask } from "../src/shared/taskTypes";
import { ManagedTaskList } from "../src/components/task/ManagedTaskList";
import { managedTasks } from "../src/components/task/managedTasks";

vi.mock("../src/components/task/managedTasks", () => ({ managedTasks: vi.fn() }));
vi.mock("../src/i18n", () => ({ useI18n: () => ({ locale: "en-US", t: (key: string, params?: { count?: number }) => params?.count == null ? key : `${key}:${params.count}` }) }));

const task = (id: string, status: KanbanTask["status"], extra: Partial<KanbanTask> = {}): KanbanTask => ({
  id, root_id: "root", task_template_id: "", task_template_name: "", status,
  created_at: "", updated_at: "", ...extra,
});
const entries = vi.mocked(managedTasks);
const props = { root: "root", node: "node", tasks: [] as KanbanTask[], managedTasks: undefined, onOpenTask: vi.fn() };
const render = (overrides: Partial<Parameters<typeof ManagedTaskList>[0]> = {}) => renderToStaticMarkup(createElement(ManagedTaskList, { ...props, ...overrides }));

beforeEach(() => { vi.clearAllMocks(); });

describe("ManagedTaskList", () => {
  it("renders nothing when there are no managed tasks", () => {
    entries.mockReturnValue([]);
    expect(render()).toBe("");
    expect(entries).toHaveBeenCalledWith("root", "node", [], undefined, undefined);
  });

  it("shows actual task status separately from an access problem", () => {
    entries.mockReturnValue([{ task: task("secret-task-id", "running", { name: "Build", last_error: "very long internal error" }) }]);
    const html = render();
    expect(html).toContain('class="pr-plan pr-managed"');
    expect(html).toContain('name="project-overview"');
    expect(html).toContain('data-status="running"');
    expect(html).toContain("task.status.running");
    expect(html).not.toContain('class="pr-managed-dot"');
    expect(html).toContain('class="pr-managed-row"');
    expect(html).not.toContain("very long internal error");
    expect(html).not.toContain("secret-task-id");
  });

  it("shows waiting for an answer, and uses task names or the first message without an internal id", () => {
    entries.mockReturnValue([
      { task: task("secret-a", "running", { pending_asks: [{ id: "ask", source: "router" }] }) },
      { task: task("secret-b", "success", { name: "Done" }) },
    ]);
    const html = render({ firstInputs: { "secret-a": "\n  First request  \nother line" } });
    expect(html).toContain("First request");
    expect(html).toContain('data-status="waiting"');
    expect(html).toContain("pr.awaitingReply");
    expect(html).toContain('data-status="success"');
    expect(html).toContain("pr.taskCount:2");
    expect(html).not.toContain("other line");
    expect(html).not.toContain("secret-a");
    expect(html).not.toContain("pr.managed-check");
  });
  it("keeps the task number, title and status without board decorations or actions", () => {
    entries.mockReturnValue([
      { task: task("a", "running", { name: "Build", task_number: 300, create_worktree: true, worktree_path: "work" }) },
      { task: task("b", "success", { name: "Done", task_number: 301, create_worktree: true, worktree_built: true }) },
    ]);
    const html = render();
    expect(html).toContain("#300");
    expect(html).toContain("#301");
    expect(html).not.toContain("task.worktreeFinishedLabel");
    expect(html).not.toContain("task.worktreeTitle");
    expect(html).not.toContain("border:1px solid color-mix");
    expect(html).toContain('class="pr-managed-name"');
    expect(html.match(/<button /g)).toHaveLength(2);
  });

  it("opens every part of a row through its single task button", () => {
    const item = task("click-task", "pending", { name: "Task" });
    const onOpenTask = vi.fn();
    entries.mockReturnValue([{ task: item }]);
    const tree = ManagedTaskList({ ...props, onOpenTask }) as any;
    const list = tree.props.children[2];
    const row = list.props.children[0];
    row.props.children.props.onClick();
    expect(onOpenTask).toHaveBeenCalledWith(item);
    expect(row.props.children.type).toBe("button");
    expect(row.props.children.props.children).toHaveLength(4);
  });

  it("distinguishes pending, started, approval, and attachment-only titles", () => {
    entries.mockReturnValue([
      { task: task("internal-a", "pending", { name: "internal-a", task_number: 8 }) },
      { task: task("internal-b", "pending", { started_at: "2026-01-01" }) },
      { task: task("internal-c", "pending", { pending_approval: { kind: "gate" } }) },
      { task: task("internal-d", "running", { router_ask: { question: "answer?" } }) },
    ]);
    const html = render({ firstInputs: { "internal-a": "[file: /secret/path]", "internal-b": "[file: /secret/other]" } });
    expect(html).toContain("#8");
    expect(html).toContain("task.defaultTitle");
    expect(html).toContain("task.column.pending");
    expect(html).toContain("task.column.waitingUser");
    expect((html.match(/class="pr-managed-state" data-status="waiting"/g) || []).length).toBe(2);
    expect(html).toContain('class="pr-managed-summary" data-status="waiting"');
    expect(html).not.toContain("internal-");
    expect(html).not.toContain("/secret/");
  });

  it("shows only the matching Run review as ordinary row status", () => {
    const item = task("reviewed", "pending", { name: "Review", runflow_id: "current" });
    entries.mockReturnValue([{ task: item, review: { run_id: "current", state: "review_timeout" } }]);
    const renderReview = (run_id: string) => {
      entries.mockReturnValue([{ task: item, review: { run_id, state: "review_timeout" } }]);
      return render({ managedTasks: [{ task_id: item.id, review: { run_id, state: "review_timeout" } }] });
    };
    expect(renderReview("current")).toContain("Review timed out");
    expect(renderReview("current")).toContain('class="pr-managed-row"');
    expect(renderReview("stale")).not.toContain("Review timed out");
  });
});

describe("managed task refresh identity", () => {
  it("changes only when the task set changes, not ordering or access state", async () => {
    const { managedTaskIdentity, managedTaskRefreshRequired } = await import("../src/components/task/useProjectWorkspace");
    const a = { task_id: "a", review: { run_id: "run-a", state: "review_timeout" } };
    const b = { task_id: "b" };
    expect(managedTaskIdentity([a, b])).toBe(managedTaskIdentity([b, { ...a, review: { run_id: "run-a", state: "review_timeout" } }, a]));
    expect(managedTaskIdentity([a])).not.toBe(managedTaskIdentity([a, b]));
    expect(managedTaskIdentity(undefined)).toBe("[]");
    const key = managedTaskIdentity([a]);
    expect(managedTaskRefreshRequired(undefined, "root", "[]")).toBe(false);
    expect(managedTaskRefreshRequired(undefined, "root", key)).toBe(true);
    expect(managedTaskRefreshRequired({ scope: "root", key }, "root", key)).toBe(false);
    expect(managedTaskRefreshRequired({ scope: "root", key }, "root", "[]")).toBe(true);
    expect(managedTaskRefreshRequired({ scope: "old", key }, "new", key)).toBe(true);
  });
});
