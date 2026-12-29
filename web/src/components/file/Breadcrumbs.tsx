import { ProjectPicker } from "../../layout/ProjectNavigation";
import { InlineEditor } from "../common/InlineEditor";
import React from "react";
import { projectNameStyle, rootBadgeButtonStyle } from "../../shared/rootBadgeStyle";
import { useI18n } from "../../i18n/index";

// 路径导航组件
export function Breadcrumbs({
  root,
  rootDisplayName,
  path,
  onPathClick,
  editingRoot = false,
  rootDraft = "",
  rootRenaming = false,
  inputRef,
  onRootDraftChange,
  onRootRenameSubmit,
  onRootRenameCancel,
  rootColor = null,
  kind = "directory",
}: {
  root?: string | null;
  rootDisplayName?: string | null;
  kind?: "directory" | "file" | "diff";
  path: string;
  onPathClick?: (path: string) => void;
  editingRoot?: boolean;
  rootDraft?: string;
  rootRenaming?: boolean;
  inputRef?: React.RefObject<HTMLInputElement | null>;
  onRootDraftChange?: (value: string) => void;
  onRootRenameSubmit?: () => void;
  onRootRenameCancel?: () => void;
  rootColor?: string | null;
}) {
  const { t } = useI18n();
  const normalizedPath =
    kind === "directory" && root && path.startsWith(root)
      ? path.slice(root.length).replace(/^\/+/, "")
      : path;
  const parts = normalizedPath.split("/").filter(Boolean);

  const getPathAt = (index: number) => {
    return parts.slice(0, index + 1).join("/");
  };

  return (
    <div
      style={{
        display: "flex",
        alignItems: "center",
        flexWrap: "wrap",
        gap: "4px",
        fontSize: "13px",
        color: "var(--text-secondary)",
        minWidth: 0,
        overflow: "clip visible",
        whiteSpace: "nowrap",
        flex: 1,
        justifyContent: "flex-start",
      }}
    >
      {root && (
        editingRoot ? (
          <InlineEditor value={rootDraft} label={t("directory.renameProject")} inputRef={inputRef}
            busy={rootRenaming} onChange={value => onRootDraftChange?.(value)}
            onSave={() => onRootRenameSubmit?.()} onCancel={() => onRootRenameCancel?.()} />
        ) : (
          <RootPicker root={root} enabled={kind !== "diff"}><button
            type="button"
            className="project-header-action"
            onClick={() => onPathClick?.(".")}
            style={{
              ...rootBadgeButtonStyle,
              ...projectNameStyle,
              background: "var(--node-badge-bg)",
              color: String(rootColor || "").trim() || "var(--text-primary)",
              cursor: "pointer",
            }}
            onMouseEnter={(e) => {
              e.currentTarget.style.textDecoration = "underline";
            }}
            onMouseLeave={(e) => {
              e.currentTarget.style.textDecoration = "none";
            }}
          >
            {rootDisplayName || root}
          </button></RootPicker>
        )
      )}
      {parts.length > 0 && (
        <div style={{ display: "flex", alignItems: "center", gap: 4, minWidth: 0, flex: "1 1 5em", overflow: "hidden" }}>
          {root && <span style={{ opacity: 0.4, fontSize: "10px", flexShrink: 0 }}>❯</span>}
          {parts.map((part, index) => (
            <React.Fragment key={index}>
              <span
                onClick={() => (kind === "directory" || index < parts.length - 1) && onPathClick?.(getPathAt(index))}
                style={{
                  fontWeight: index === parts.length - 1 ? 600 : 400,
                  color:
                    index === parts.length - 1 ? "var(--text-primary)" : "inherit",
                  cursor: kind === "directory" || index < parts.length - 1 ? "pointer" : "default",
                  flexShrink: index === parts.length - 1 ? 0 : 1,
                  overflow: "hidden",
                  textOverflow: "ellipsis",
                }}
                onMouseEnter={(e) => {
                  if (kind === "directory" || index < parts.length - 1) e.currentTarget.style.textDecoration = "underline";
                }}
                onMouseLeave={(e) => {
                  e.currentTarget.style.textDecoration = "none";
                }}
              >
                {part}
              </span>
              {index < parts.length - 1 && (
                <span style={{ opacity: 0.4, fontSize: "10px", flexShrink: 0 }}>
                  ❯
                </span>
              )}
            </React.Fragment>
          ))}
        </div>
      )}
    </div>
  );
}

function RootPicker({ root, enabled, children }: { root: string; enabled: boolean; children: React.ReactNode }) {
  return enabled ? <ProjectPicker root={root}>{children}</ProjectPicker> : <>{children}</>;
}
