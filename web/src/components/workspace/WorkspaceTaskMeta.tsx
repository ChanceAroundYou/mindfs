import React from "react";
import { WorktreeIcon } from "../common/WorktreeIcon";
import { taskWorktreeTone, type WorktreeTagState } from "../task/taskStyles";

// Match the node color used by the project picker and chat header.
export function workspaceProjectColor(color?: string | null) {
  return color?.trim() || "var(--text-secondary)";
}

export function TaskWorktreeIcon({ state, label }: { state: WorktreeTagState; label: string }) {
  return (
    <span role="img" aria-label={label} title={label} data-worktree={state}
      style={{ display: "inline-flex", flexShrink: 0, color: taskWorktreeTone[state] }}>
      <WorktreeIcon state={state} />
    </span>
  );
}
