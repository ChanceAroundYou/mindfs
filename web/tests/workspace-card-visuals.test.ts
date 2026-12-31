import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { taskCardSurfaceStyle } from "../src/components/task/taskStyles";
import type { KanbanTask } from "../src/shared/taskTypes";

const source = (path: string) => readFileSync(new URL(`../src/components/${path}`, import.meta.url), "utf8");

describe("workspace card visuals", () => {
  it("uses one neutral border for task states and selection", () => {
    for (const status of ["pending", "running", "cancelled", "success"]) {
      for (const selected of [false, true]) {
        expect(taskCardSurfaceStyle({ status } as KanbanTask, selected).border).toBe("1px solid var(--border-color)");
      }
    }
  });

  it("keeps the mobile filter in the toolbar and uses neutral session borders", () => {
    const board = source("workspace/WorkspaceBoard.tsx");
    expect(board.indexOf('aria-haspopup="dialog"')).toBeLessThan(board.indexOf('<WorkspaceQuickLaunch'));
    expect(board).toContain('border: "1px solid var(--border-color)", borderRadius: 8, minHeight: 40');
    expect(board).toContain('<BottomSheet isOpen={sheet} onClose={close}>');
  });

  it("uses the node color for the task number and session icon and no tab background", () => {
    const card = source("task/TaskCardRows.tsx");
    expect(card).toContain('color: workspaceColor || "var(--accent-color)"');
    expect(card).toContain('<ModeIcon type="task" size={16} color={nodeColor || undefined} />');
    expect(source("shell/MainViewSwitcher.tsx")).toContain('background: "transparent"');
  });
});
