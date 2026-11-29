import React, { useEffect, useRef, useState } from "react";
import { useI18n } from "../../i18n/index";
import { SESSION_MAINTENANCE_EVENT } from "../../shared/sessionMaintenance";
import { menuItemStyle } from "../../shared/styles";

/**
 * 会话标题栏右侧的 ⋯ 菜单（重命名 / 维护 / 归档 / 删除）。
 *
 * 「修改目录」已迁到标题栏的工作区按钮（SessionWorktreeButton → SessionWorktreePanel），
 * 这里只留会话级的管理动作。「会话维护」仍只发事件，面板由 AppRootView 挂载，菜单不碰 services。
 */
export function SessionHeaderMenu({
  agent,
  rootId,
  nodeId,
  sessionKey,
  archived,
  running,
  onRename,
  onArchive,
  onDelete,
}: {
  agent?: string;
  rootId?: string | null;
  nodeId?: string;
  sessionKey?: string;
  archived?: boolean;
  /** 有回合在跑（presence !== idle）。 */
  running?: boolean;
  /** 重命名：弹输入框与落库都在 app 层（视图层不许直接调 dialog 服务）。 */
  onRename: () => void;
  onArchive: (archived: boolean) => void;
  onDelete: () => void;
}) {
  const { t } = useI18n();
  const [menuOpen, setMenuOpen] = useState(false);
  const menuRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!menuOpen) return;
    const onDocClick = (event: MouseEvent) => {
      if (menuRef.current && !menuRef.current.contains(event.target as Node)) {
        setMenuOpen(false);
      }
    };
    document.addEventListener("mousedown", onDocClick);
    return () => document.removeEventListener("mousedown", onDocClick);
  }, [menuOpen]);

  const closeMenu = () => setMenuOpen(false);

  return (
    <div ref={menuRef} style={{ position: "relative", flexShrink: 0 }}>
      <button
        type="button"
        onClick={() => setMenuOpen((open) => !open)}
        aria-label={t("sessionList.menu")}
        title={t("sessionList.menu")}
        style={{
          width: "28px",
          height: "28px",
          borderRadius: "8px",
          border: "none",
          background: menuOpen ? "rgba(0, 0, 0, 0.06)" : "transparent",
          color: "var(--text-secondary)",
          display: "inline-flex",
          alignItems: "center",
          justifyContent: "center",
          cursor: "pointer",
          outline: "none",
        }}
      >
        <svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
          <circle cx="12" cy="5" r="1.8" />
          <circle cx="12" cy="12" r="1.8" />
          <circle cx="12" cy="19" r="1.8" />
        </svg>
      </button>
      {menuOpen ? (
        <div
          style={{
            position: "absolute",
            top: "calc(100% + 6px)",
            right: 0,
            width: "min(140px, calc(100vw - 16px))",
            padding: "6px",
            borderRadius: "10px",
            border: "1px solid var(--border-color)",
            background: "var(--menu-bg)",
            boxShadow: "0 12px 30px rgba(15, 23, 42, 0.14)",
            zIndex: 20,
          }}
        >
          <button type="button" onClick={() => {
              closeMenu();
              onRename();
            }} style={menuItemStyle}>
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M12 20h9" />
              <path d="M16.5 3.5a2.12 2.12 0 1 1 3 3L7 19l-4 1 1-4 12.5-12.5z" />
            </svg>
            {t("sessionList.rename")}
          </button>
          <button
            type="button"
            disabled={!sessionKey}
            onClick={() => {
              closeMenu();
              window.dispatchEvent(
                new CustomEvent(SESSION_MAINTENANCE_EVENT, {
                  detail: { sessionKey, rootId, nodeId, agent, running },
                }),
              );
            }}
            style={menuItemStyle}
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M12 3v3m0 12v3m9-9h-3M6 12H3m14.5-6.5-2.1 2.1M8.6 15.4l-2.1 2.1m0-11 2.1 2.1m7.8 7.8 2.1 2.1" />
              <circle cx="12" cy="12" r="3" />
            </svg>
            {t("sessionMaintenance.menu")}
          </button>
          <button
            type="button"
            onClick={() => {
              closeMenu();
              onArchive(!archived);
            }}
            style={menuItemStyle}
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <rect x="3" y="4" width="18" height="4" rx="1" />
              <path d="M5 8v11a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1V8" />
              <path d="M10 12h4" />
            </svg>
            {archived ? t("sessionList.unarchive") : t("sessionList.archive")}
          </button>
          <button
            type="button"
            onClick={() => {
              closeMenu();
              onDelete();
            }}
            style={{ ...menuItemStyle, color: "#dc2626" }}
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <polyline points="3 6 5 6 21 6" />
              <path d="M19 6l-1 14H6L5 6" />
              <path d="M10 11v6" />
              <path d="M14 11v6" />
              <path d="M9 6V4h6v2" />
            </svg>
            {t("common.delete")}
          </button>
        </div>
      ) : null}
    </div>
  );
}