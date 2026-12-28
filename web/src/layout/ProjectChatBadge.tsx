import React from "react";
import { useI18n } from "../i18n";
import { rootBadgeButtonStyle } from "../shared/rootBadgeStyle";
import { ProjectNavigation } from "./ProjectNavigation";

export function ProjectChatBadge({ rootId, nodeId, rootColor, rootDisplayName, onRootClick, maxWidth = "100%" }: {
  rootId: string;
  nodeId?: string;
  rootColor?: string | null;
  rootDisplayName?: string;
  onRootClick?: (rootId: string) => void;
  maxWidth?: string;
}) {
  const projects = React.useContext(ProjectNavigation);
  const { t } = useI18n();
  const projectChatLabel = projects ? t("pr.openMainChat", { project: rootDisplayName || rootId }) : undefined;
  return (
    <button
      type="button"
      title={projectChatLabel}
      aria-label={projectChatLabel}
      onClick={() => projects ? projects.chat(rootId, nodeId ?? projects.node) : onRootClick?.(rootId)}
      style={{
        ...rootBadgeButtonStyle,
        background: "var(--node-badge-bg)",
        color: String(rootColor || "").trim() || "var(--text-primary)",
        flexShrink: 1,
        maxWidth, display: "inline-flex", alignItems: "center", gap: 4,
        cursor: projects || onRootClick ? "pointer" : "default",
      }}
    >
      <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{rootDisplayName || rootId}</span>
      {projects && (
        <svg aria-hidden="true" width="14" height="14" viewBox="0 0 24 24" fill="none"
          stroke="currentColor" strokeWidth="1.8" strokeLinejoin="round" strokeLinecap="round" style={{ flexShrink: 0 }}>
          <path d="M6 3h12a4 4 0 0 1 4 4v7a4 4 0 0 1-4 4h-8l-6 4v-5a4 4 0 0 1-2-3V7a4 4 0 0 1 4-4Z" />
          <path d="M12 7v3m-5 4v-4h10v4" />
        </svg>
      )}
    </button>
  );
}
