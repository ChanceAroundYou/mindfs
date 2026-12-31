import React from "react";
import { EditIcon, TrashIcon } from "../common/ActionIcons";
import { useI18n } from "../../i18n/index";
import { renderToolIcon } from "../stream/toolCallIcons";
import { LocalPanel } from "./ProjectAddPopover";
import { useFileOperationActions } from "../../hooks/useFileOperationActions";
import { useFileOperationMove } from "../../hooks/useFileOperationMove";

export function FileMenuIcon({ action }: { action: "download" | "edit" | "delete" | "rename" | "move" | "copy" }) {
  let icon: React.ReactNode;
  if (action === "edit") {
    icon = renderToolIcon("edit");
  } else if (action === "delete") {
    icon = <TrashIcon size={14} style={{ flexShrink: 0 }} />;
  } else if (action === "download") {
    icon = <svg width="18" height="18" viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <path fill="currentColor" d="M16.59 9H15V4c0-.55-.45-1-1-1h-4c-.55 0-1 .45-1 1v5H7.41c-.89 0-1.34 1.08-.71 1.71l4.59 4.59c.39.39 1.02.39 1.41 0l4.59-4.59c.63-.63.19-1.71-.7-1.71M5 19c0 .55.45 1 1 1h12c.55 0 1-.45 1-1s-.45-1-1-1H6c-.55 0-1 .45-1 1" />
    </svg>;
  } else if (action === "copy") {
    icon = <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><rect x="8" y="8" width="13" height="13" rx="2" /><path d="M16 8V5a2 2 0 0 0-2-2H5a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2h3" /></svg>;
  } else {
    icon = <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      {action === "rename" ? <EditIcon size={14} /> : <><path d="M20 10V7a2 2 0 0 0-2-2h-6l-2-2H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h7" /><path d="M14 16h8m-3-3 3 3-3 3" /></>}
    </svg>;
  }
  return <span aria-hidden="true" style={{ width: 18, height: 18, display: "inline-flex", alignItems: "center", justifyContent: "center", flexShrink: 0 }}>{icon}</span>;
}

export const fileMenuItemStyle: React.CSSProperties = {
  width: "100%", border: "none", background: "transparent", color: "var(--text-primary)",
  borderRadius: 8, padding: "8px 10px", textAlign: "left", cursor: "pointer", fontSize: 12,
  display: "flex", alignItems: "center", gap: 8,
};

export function FileOperationItems({ root, path, onComplete, onMove, onRename }: {
  onRename: () => void;
  root: string; path: string; onComplete: () => void | Promise<void>; onMove: () => void;
}) {
  const { t } = useI18n();
  const { busy, submit } = useFileOperationActions({ root, path, onComplete, t });
  return <>
    {(["delete", "rename", "move"] as const).map(value => <button key={value} type="button" role="menuitem" disabled={busy} style={{ ...fileMenuItemStyle, color: value === "delete" ? "#dc2626" : undefined }} onClick={() => {
      if (value === "move") onMove();
      else if (value === "rename") onRename();
      else void submit(value);
    }}><FileMenuIcon action={value} /><span>{t(`fileOperation.${value}`)}</span></button>)}
  </>;
}

export const menuOverlayStyle: React.CSSProperties = {
  position: "absolute", top: "calc(100% + 6px)", right: 0, zIndex: 30,
};

export const moreMenuPopoverStyle: React.CSSProperties = {
  position: "absolute",
  top: "calc(100% + 6px)",
  right: 0,
  minWidth: "176px",
  padding: "6px",
  borderRadius: "10px",
  border: "1px solid var(--border-color)",
  background: "var(--menu-bg)",
  boxShadow: "0 12px 30px rgba(15, 23, 42, 0.14)",
  zIndex: 20,
};

export function MoreMenuButton({ open, label, onClick }: {
  open: boolean;
  label: string;
  onClick: () => void;
}) {
  return <button
    type="button"
    onClick={onClick}
    aria-label={label}
    aria-haspopup="menu"
    aria-expanded={open}
    style={{
      width: "28px", height: "28px", borderRadius: "8px", border: "none",
      background: open ? "rgba(0, 0, 0, 0.06)" : "transparent",
      color: "var(--text-secondary)", display: "inline-flex", alignItems: "center",
      justifyContent: "center", cursor: "pointer", outline: "none",
    }}
  >
    <svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
      <circle cx="12" cy="5" r="1.8" />
      <circle cx="12" cy="12" r="1.8" />
      <circle cx="12" cy="19" r="1.8" />
    </svg>
  </button>;
}

export function MoveFilePopover({ root, rootPath, path, onComplete }: {
  root: string; rootPath?: string; path: string; onComplete: () => void | Promise<void>;
}) {
  const { t } = useI18n();
  const { dirs, browse, submit } = useFileOperationMove({ root, rootPath, path, onComplete });
  return <LocalPanel localState={dirs} onLocalNavigate={target => void browse(target)} onLocalSelect={() => {}} onLocalAdd={() => void submit()} localActionLabel={t("fileOperation.moveHere")} localDisabledAddedRoot={false} localBrowseOnly />;
}
