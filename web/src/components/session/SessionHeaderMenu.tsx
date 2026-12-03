import React, { useEffect, useRef, useState } from "react";
import { useI18n } from "../../i18n/index";
import { copyText } from "../../platform/clipboard";
import { SESSION_HEALTH_EVENT, SESSION_MAINTENANCE_EVENT, shortSessionKey } from "../../shared/sessionMaintenance";
import { menuItemStyle } from "../../shared/styles";

/**
 * 会话标题栏右侧的 ⋯ 菜单（会话信息 / 体检 / 重命名 / 维护 / 归档 / 删除）。
 *
 * 「修改目录」已迁到标题栏的工作区按钮（SessionWorktreeButton → SessionWorktreePanel），
 * 这里只留会话级的管理动作。「会话维护」仍只发事件，面板由 AppRootView 挂载，菜单不碰 services。
 */
export function SessionHeaderMenu({
  agent,
  rootId,
  nodeId,
  sessionKey,
  nodeLabel,
  projectName,
  sessionName,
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
  /** 当前会话所在节点、项目与会话名；用于菜单顶部的一键复制。 */
  nodeLabel?: string;
  projectName?: string;
  sessionName?: string;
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
  const [identityCopied, setIdentityCopied] = useState(false);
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
  const identityNumber = sessionKey ? shortSessionKey(sessionKey) : "";
  const identityText = [
    `${t("sessionHealth.identityNode")}: ${nodeLabel || "-"}`,
    `${t("sessionHealth.identityProject")}: ${projectName || "-"}`,
    `${t("sessionHealth.identitySession")}: ${sessionName || "-"}`,
    `${t("sessionHealth.identityNumber")}: ${identityNumber || "-"}`,
  ].join("\n");
  const copyIdentity = () => {
    void copyText(identityText)
      .then(() => {
        setIdentityCopied(true);
        window.setTimeout(() => setIdentityCopied(false), 1500);
      })
      .catch(() => setIdentityCopied(false));
  };
  const identityRow = (label: string, value?: string) => (
    <div style={{ display: "flex", gap: 6, fontSize: 12, minWidth: 0 }}>
      <span style={{ color: "var(--text-secondary)", flexShrink: 0 }}>{label}</span>
      <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{value || "—"}</span>
    </div>
  );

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
            width: "min(260px, calc(100vw - 16px))",
            padding: "6px",
            borderRadius: "10px",
            border: "1px solid var(--border-color)",
            background: "var(--menu-bg)",
            boxShadow: "0 12px 30px rgba(15, 23, 42, 0.14)",
            zIndex: 20,
          }}
        >
          <div style={{ padding: "6px 8px 9px", borderBottom: "1px solid var(--border-color)", display: "flex", flexDirection: "column", gap: 4 }}>
            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
              <span style={{ fontSize: 11, fontWeight: 700, color: "var(--text-secondary)", letterSpacing: "0.02em" }}>
                {t("sessionHealth.identity")}
              </span>
              <button
                type="button"
                onClick={copyIdentity}
                title={identityCopied ? t("sessionHealth.copied") : t("sessionHealth.copyIdentity")}
                aria-label={identityCopied ? t("sessionHealth.copied") : t("sessionHealth.copyIdentity")}
                style={{
                  width: "24px",
                  height: "24px",
                  padding: 0,
                  border: "none",
                  borderRadius: "6px",
                  background: "transparent",
                  color: identityCopied ? "var(--status-good, #15803d)" : "var(--text-secondary)",
                  display: "inline-flex",
                  alignItems: "center",
                  justifyContent: "center",
                  cursor: "pointer",
                  flexShrink: 0,
                }}
              >
                {identityCopied ? (
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <path d="m5 13 4 4L19 7" />
                  </svg>
                ) : (
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <rect x="9" y="9" width="11" height="11" rx="2" />
                    <path d="M5 15V5a2 2 0 0 1 2-2h10" />
                  </svg>
                )}
              </button>
            </div>
            {identityRow(t("sessionHealth.identityNode"), nodeLabel)}
            {identityRow(t("sessionHealth.identityProject"), projectName)}
            {identityRow(t("sessionHealth.identitySession"), sessionName)}
            {identityRow(t("sessionHealth.identityNumber"), identityNumber)}
          </div>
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
              // 带着当前会话身份打开体检：首屏聚焦当前会话，其余收进次级入口。
              window.dispatchEvent(
                new CustomEvent(SESSION_HEALTH_EVENT, {
                  detail: sessionKey
                    ? { sessionKey, rootId: rootId ?? undefined, nodeId, agent, running, projectName, sessionName }
                    : undefined,
                }),
              );
            }}
            style={menuItemStyle}
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M3 12h4l2-7 4 14 2-7h6" />
            </svg>
            {t("sessionHealth.menu")}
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