import { ChevronIcon } from "../common/ChevronIcon";
import React from "react";
import { createPortal } from "react-dom";
import type { AgentStatus } from "../../shared/agentTypes";

export function AgentMenuPortal({
  enabled,
  children,
}: {
  enabled: boolean;
  children: React.ReactNode;
}) {
  if (enabled && typeof document !== "undefined") {
    return createPortal(children, document.body);
  }
  return <>{children}</>;
}

export const AGENT_MENU_MAX_BODY_HEIGHT = 344;

export function SectionHeader({
  title,
  expanded,
  onToggle,
  topBorder = false,
  value,
}: {
  title: string;
  expanded: boolean;
  onToggle: () => void;
  topBorder?: boolean;
  value?: string;
}) {
  return (
    <button
      type="button"
      aria-expanded={expanded}
      onClick={onToggle}
      style={{
        display: "flex",
        alignItems: "center",
        justifyContent: "space-between",
        width: "100%",
        minWidth: 0,
        padding: "10px 12px",
        border: "none",
        borderTop: topBorder ? "1px solid var(--menu-divider)" : "none",
        background: expanded ? "var(--selection-bg)" : "transparent",
        color: "var(--text-primary)",
        textAlign: "left",
        cursor: "pointer",
      }}
    >
      <span
        style={{
          flex: "0 0 auto",
          fontSize: "11px",
          fontWeight: 700,
          letterSpacing: "0.08em",
          textTransform: "uppercase",
          color: expanded ? "var(--accent-color)" : "var(--text-secondary)",
          whiteSpace: "nowrap",
        }}
      >
        {title}
      </span>
      <span
        style={{
          display: "inline-flex",
          alignItems: "center",
          justifyContent: "flex-end",
          gap: "8px",
          flex: "1 1 auto",
          minWidth: 0,
          marginLeft: "8px",
        }}
      >
        {value ? (
          <span
            title={value}
            style={{
              minWidth: 0,
              fontSize: "11px",
              color: "var(--text-secondary)",
              whiteSpace: "nowrap",
              maxWidth: "92px",
              overflow: "hidden",
              textOverflow: "ellipsis",
              direction: "rtl",
              textAlign: "left",
            }}
          >
            {value}
          </span>
        ) : null}
        <SelectorChevron expanded={expanded} />
      </span>
    </button>
  );
}

export function SelectorChevron({ expanded }: { expanded: boolean }) {
  return <ChevronIcon open={expanded} color={expanded ? "var(--accent-color)" : "var(--text-secondary)"} />;
}

export function sectionItemStyle(
  selected: boolean,
  topBorder = false,
  opacity = 1,
): React.CSSProperties {
  return {
    display: "flex",
    flexDirection: "column",
    alignItems: "flex-start",
    gap: "2px",
    width: "100%",
    minWidth: 0,
    padding: "10px 12px",
    border: "none",
    borderTop: topBorder ? "1px solid var(--menu-divider)" : "none",
    background: selected ? "var(--selection-bg)" : "transparent",
    color: selected ? "var(--accent-color)" : "var(--text-primary)",
    textAlign: "left",
    cursor: "pointer",
    opacity,
  };
}

export function ModelMenuItem({
  item,
  selected,
  topBorder,
  onSelect,
  agentName,
}: {
  item: NonNullable<AgentStatus["models"]>[number];
  selected: boolean;
  topBorder: boolean;
  onSelect: (agent: string, model?: string) => void;
  agentName: string;
}) {
  return (
    <button
      type="button"
      onClick={() => onSelect(agentName, item.id)}
      style={sectionItemStyle(selected, topBorder, item.hidden ? 0.66 : 1)}
      title={item.description || item.id}
    >
      <span style={{ fontSize: "13px", fontWeight: 500 }}>
        {item.name || item.id}
      </span>
      {item.description ? (
        <span
          style={{
            fontSize: "11px",
            color: "var(--text-secondary)",
            whiteSpace: "normal",
            overflowWrap: "anywhere",
            wordBreak: "break-word",
          }}
        >
          {item.description}
        </span>
      ) : item.hidden ? (
        <span
          style={{
            fontSize: "11px",
            color: "var(--text-secondary)",
          }}
        >
          hidden
        </span>
      ) : null}
    </button>
  );
}
