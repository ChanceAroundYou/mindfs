import React from "react";
import type { WorktreeTagState } from "../task/taskStyles";

// Preserve the node hue while lifting contrast against both panel themes.
export function workspaceProjectColor(color?: string | null) {
  return color ? `color-mix(in srgb, ${color} 72%, var(--text-color))` : "var(--text-secondary)";
}

const tones = { enabled: "var(--status-ok-text)", none: "var(--text-secondary)", finished: "var(--accent-color)" };

export function TaskWorktreeIcon({ state, label }: { state: WorktreeTagState; label: string }) {
  return (
    <span role="img" aria-label={label} title={label} data-worktree={state}
      style={{ display: "inline-flex", flexShrink: 0, color: tones[state] }}>
      <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor"
        strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
        <circle cx="6" cy="18" r="2.5" />
        <path d="M6 15.5V4" />
        {state === "finished" ? <path d="m10 11 4 4 7-9" /> : <>
          <circle cx="18" cy="6" r="2.5" />
          <path d="M18 9q0 6-9 8" />
          {state === "none" && <path d="M3 2l18 20" strokeWidth="2.6" />}
        </>}
      </svg>
    </span>
  );
}

export function WorkspaceTaskMeta({ number, project, color, state, label, children }: {
  number: string;
  project?: string;
  color: string;
  state: WorktreeTagState;
  label: string;
  children?: React.ReactNode;
}) {
  return <>
    <span style={{ color: "color-mix(in srgb, var(--accent-color) 75%, var(--text-color))", fontWeight: 650 }}>{number}</span>
    <TaskWorktreeIcon state={state} label={label} />
    {children}
    <span title={project} style={{ marginLeft: "auto", color: workspaceProjectColor(color),
      overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontWeight: 650 }}>
      {project}
    </span>
  </>;
}
