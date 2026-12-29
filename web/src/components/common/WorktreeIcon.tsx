import type { WorktreeTagState } from "../task/taskStyles";

/** The parent supplies the accessible label and ink, including for toggles. */
export function WorktreeIcon({ size = 15, state = "enabled" }: { size?: number; state?: WorktreeTagState }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" aria-hidden="true"
      stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <line x1="6" y1="3" x2="6" y2="15" />
      <circle cx="6" cy="18" r="3" />
      {state === "finished" ? <path d="m10 11 4 4 7-9" /> : <>
        <circle cx="18" cy="6" r="3" />
        <path d="M18 9a9 9 0 0 1-9 9" />
        {state === "none" && <path d="M3 2l18 20" strokeWidth="2.6" />}
      </>}
    </svg>
  );
}
