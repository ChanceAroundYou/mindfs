import React from "react";
import { WorktreeIcon } from "../common/WorktreeIcon";
import { worktreeTone, type WorktreeTagState } from "../task/taskStyles";

// Preserve the node hue while lifting contrast against both panel themes.
export function workspaceProjectColor(color?: string | null) {
  return color ? `color-mix(in srgb, ${color} 72%, var(--text-color))` : "var(--text-secondary)";
}

export function TaskWorktreeIcon({ state, label }: { state: WorktreeTagState; label: string }) {
  return (
    <span role="img" aria-label={label} title={label} data-worktree={state}
      style={{ display: "inline-flex", flexShrink: 0, color: worktreeTone[state] }}>
      <WorktreeIcon state={state} />
    </span>
  );
}
