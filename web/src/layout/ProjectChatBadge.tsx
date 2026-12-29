import React from "react";
import { useI18n } from "../i18n";
import { rootBadgeButtonStyle } from "../shared/rootBadgeStyle";
import { ProjectNavigation } from "./ProjectNavigation";
import { ModeIcon } from "../components/agent/ModeIcon";

export function ProjectChatBadge({ rootId, nodeId, rootColor, rootDisplayName, onRootClick, wrapName, grouped, maxWidth = "100%" }: {
  rootId: string;
  nodeId?: string;
  rootColor?: string | null;
  rootDisplayName?: string;
  onRootClick?: (rootId: string) => void;
  wrapName?: boolean;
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
        ...(grouped && { background: "transparent", paddingInline: 0 }),
        minWidth: 0,
        color: String(rootColor || "").trim() || "var(--text-primary)",
        flexShrink: 1,
        maxWidth, display: "inline-flex", alignItems: "center", gap: 4,
        cursor: projects || onRootClick ? "pointer" : "default",
      }}
    >
      <span style={wrapName ? { whiteSpace: "normal", overflowWrap: "anywhere", textAlign: "left" } : { overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{rootDisplayName || rootId}</span>
      {projects && <ModeIcon type="chat" size={14} color={String(rootColor || "").trim() || "var(--text-primary)"} style={{ flexShrink: 0 }} />}
    </button>
  );
}
