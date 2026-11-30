import React from "react";
import { useI18n } from "../../i18n/index";
import { useLocalIdentityPanel } from "./useLocalIdentityPanel";

/**
 * 本机身份区：显示当前实例的角色 / 配置档，并提供配置档切换与重启。
 *
 * 数据与副作用都在 `useLocalIdentityPanel`；远程访问、跨站请求或旧版本会拿到
 * 403/404，hook 判定不可用后本组件整段返回 null。
 */

const SECTION_STYLE: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 6,
  padding: "8px 10px",
  marginBottom: 10,
  borderRadius: 10,
  border: "1px solid var(--border-color)",
  background: "var(--surface-subtle, transparent)",
};

const ROW_STYLE: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: 6,
  flexWrap: "wrap",
  fontSize: 11,
};

const META_LABEL_STYLE: React.CSSProperties = {
  color: "var(--text-secondary)",
};

const TAG_STYLE: React.CSSProperties = {
  fontSize: 10,
  lineHeight: "16px",
  padding: "0 6px",
  borderRadius: 999,
  border: "1px solid var(--border-color)",
  color: "var(--text-secondary)",
  whiteSpace: "nowrap",
};

const BUTTON_STYLE: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  background: "transparent",
  borderRadius: 6,
  padding: "2px 8px",
  fontSize: 11,
  cursor: "pointer",
  whiteSpace: "nowrap",
};

export function LocalIdentitySection(): React.ReactElement | null {
  const { t } = useI18n();
  const panel = useLocalIdentityPanel();
  if (!panel.visible) return null;

  const roleText =
    panel.role === "controller"
      ? t("nodeManager.roleController")
      : panel.role === "edge"
        ? t("nodeManager.roleEdge")
        : panel.role === "worker"
          ? t("nodeManager.workerNode")
          : t("deviceIdentity.unavailable");

  return (
    <div style={SECTION_STYLE}>
      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
        <span style={{ fontSize: 12, fontWeight: 600 }}>{t("deviceIdentity.title")}</span>
        <button
          type="button"
          disabled={panel.pendingAction !== ""}
          onClick={() => void panel.restart()}
          style={BUTTON_STYLE}
        >
          {t("deviceIdentity.restart")}
        </button>
      </div>

      <div style={ROW_STYLE}>
        <span style={META_LABEL_STYLE}>{t("deviceIdentity.current")}</span>
        <span style={{ fontWeight: 600 }}>{panel.profileName || t("deviceIdentity.unavailable")}</span>
        <span style={TAG_STYLE}>{roleText}</span>
        {panel.explicit ? <span style={TAG_STYLE}>{t("deviceIdentity.explicit")}</span> : null}
        {panel.busy ? (
          <span style={{ ...TAG_STYLE, color: "#dc2626", borderColor: "#dc2626" }}>{t("deviceIdentity.busy")}</span>
        ) : null}
        {panel.requiresManual ? <span style={TAG_STYLE}>{t("deviceIdentity.restartNeeded")}</span> : null}
      </div>

      {panel.controllerURL ? (
        <div style={ROW_STYLE}>
          <span style={META_LABEL_STYLE}>{t("deviceIdentity.controllerUrl", { url: panel.controllerURL })}</span>
        </div>
      ) : null}

      {panel.lastError ? (
        <div style={{ ...ROW_STYLE, color: "#dc2626", overflowWrap: "anywhere" }}>
          {t("deviceIdentity.lastError", { error: panel.lastError })}
        </div>
      ) : null}

      {panel.profiles.length > 0 ? (
        <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
          {panel.profiles.map((profile) => (
            <div key={profile.name} style={{ display: "flex", alignItems: "center", gap: 6, fontSize: 11 }}>
              <span style={{ minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                {profile.name}
              </span>
              {profile.active ? (
                <span style={{ ...TAG_STYLE, color: "#16a34a", borderColor: "#16a34a" }}>
                  {t("deviceIdentity.active")}
                </span>
              ) : null}
              <span style={{ flex: 1 }} />
              <button
                type="button"
                disabled={profile.active || panel.switchingDisabled}
                onClick={() => void panel.switchProfile(profile.name)}
                style={BUTTON_STYLE}
              >
                {panel.pendingAction === profile.name ? "…" : t("deviceIdentity.switch")}
              </button>
            </div>
          ))}
        </div>
      ) : null}

      {panel.notice ? <div style={{ fontSize: 11, color: "#16a34a" }}>{panel.notice}</div> : null}
      {panel.actionError ? (
        <div style={{ fontSize: 11, color: "#dc2626", overflowWrap: "anywhere" }}>{panel.actionError}</div>
      ) : null}
    </div>
  );
}