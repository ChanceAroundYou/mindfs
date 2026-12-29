import React from "react";
import { useI18n } from "../i18n";
import { projectNameStyle, rootBadgeButtonStyle } from "../shared/rootBadgeStyle";
import { ProjectNavigation } from "./ProjectNavigation";
import { ModeIcon } from "../components/agent/ModeIcon";

export function ProjectChatBadge({ rootId, nodeId, rootColor, rootDisplayName, onRootClick, grouped, maxWidth = "100%" }: {
  rootId: string;
  nodeId?: string;
  rootColor?: string | null;
  rootDisplayName?: string;
  onRootClick?: (rootId: string) => void;
  grouped?: boolean;
  maxWidth?: string;
}) {
  const projects = React.useContext(ProjectNavigation);
  const { t } = useI18n();
  const projectChatLabel = projects ? t("pr.openMainChat", { project: rootDisplayName || rootId }) : undefined;
  return (
    <button
      type="button"
      className="project-header-action"
      title={projectChatLabel}
      aria-label={projectChatLabel}
      onClick={() => projects ? projects.chat(rootId, nodeId ?? projects.node) : onRootClick?.(rootId)}
      style={{
        ...rootBadgeButtonStyle,
        ...projectNameStyle,
        ...(grouped && { background: "transparent", paddingInline: 0, flexShrink: 1 }),
        color: String(rootColor || "").trim() || "var(--text-primary)",
        maxWidth, display: "inline-flex", alignItems: "center", gap: 4,
        cursor: projects || onRootClick ? "pointer" : "default",
      }}
    >
      <span style={{ minWidth: 0 }}>{rootDisplayName || rootId}</span>
      {projects && <ModeIcon type="chat" size={14} color={String(rootColor || "").trim() || "var(--text-primary)"} style={{ flexShrink: 0 }} />}
    </button>
  );
}
