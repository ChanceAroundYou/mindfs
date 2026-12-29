import { PlusIcon as SharedPlusIcon, TrashIcon as SharedTrashIcon, EditIcon } from "../common/ActionIcons";
import type { CSSProperties } from "react";

/** Icons shared by the chat composer and PromptEditor. */
export function PlusIcon({ size = 16, color, style }: { size?: number; color?: string; style?: CSSProperties }) {
  return <SharedPlusIcon size={size} color={color} style={style} />;
}

export function SendIcon({ size = 16 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <line x1="12" y1="19" x2="12" y2="5" />
      <polyline points="5 12 12 5 19 12" />
    </svg>
  );
}

export function CancelIcon({ size = 16 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
      <rect x="4" y="4" width="16" height="16" rx="2.5" />
    </svg>
  );
}

export function SpinnerIcon({ size = 14 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round" style={{ animation: "spin 1s linear infinite" }} aria-hidden="true">
      <path d="M21 12a9 9 0 1 1-6.219-8.56" />
    </svg>
  );
}

export function PencilIcon({ size = 13, color, style }: { size?: number; color?: string; style?: CSSProperties }) {
  return <EditIcon size={size} color={color} style={style} />;
}

export function TrashIcon({ size = 14, color, style }: { size?: number; color?: string; style?: CSSProperties }) {
  return <SharedTrashIcon size={size} color={color} style={style} />;
}
