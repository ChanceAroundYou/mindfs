import React from "react";

export type ActionIconProps = {
  size?: number;
  color?: string;
  style?: React.CSSProperties;
};

type ActionIconName = "board" | "trash" | "plus" | "edit" | "close" | "copy";

const paths: Record<ActionIconName, React.ReactNode> = {
  board: <path d="M4 4h4.5v16H4zm5.75 0h4.5v10h-4.5zm5.75 0H20v13h-4.5z" />,
  trash: (
    <>
      <polyline points="3 6 5 6 21 6" />
      <path d="M19 6l-1 14H6L5 6" />
      <path d="M10 11v6M14 11v6M9 6V4h6v2" />
    </>
  ),
  plus: <path d="M12 5v14M5 12h14" />,
  edit: <path d="M12 20h9M16.5 3.5a2.12 2.12 0 1 1 3 3L7 19l-4 1 1-4 12.5-12.5z" />,
  close: <path d="M18 6L6 18M6 6l12 12" />,
  copy: (
    <>
      <path fill="currentColor" d="M20 2H10c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2m0 12H10V4h10z" />
      <path fill="currentColor" d="M14 20H4V10h2V8H4c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2v-2h-2z" />
    </>
  ),
};

function ActionIcon({ name, size = 16, color, style }: ActionIconProps & { name: ActionIconName }) {
  const filled = name === "copy" || name === "board";
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill={filled ? "currentColor" : "none"}
      stroke={filled ? "none" : "currentColor"}
      strokeWidth={name === "plus" ? 2.2 : 2}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      style={{ ...(color ? { color } : {}), ...style }}
    >
      {paths[name]}
    </svg>
  );
}

export function BoardIcon(props: ActionIconProps) {
  return <ActionIcon name="board" {...props} />;
}

export function TrashIcon(props: ActionIconProps) {
  return <ActionIcon name="trash" {...props} />;
}

export function PlusIcon(props: ActionIconProps) {
  return <ActionIcon name="plus" {...props} />;
}

export function EditIcon(props: ActionIconProps) {
  return <ActionIcon name="edit" {...props} />;
}

export function CloseIcon(props: ActionIconProps) {
  return <ActionIcon name="close" {...props} />;
}

export function CopyIcon(props: ActionIconProps) {
  return <ActionIcon name="copy" {...props} />;
}
