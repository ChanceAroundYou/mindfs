import React from "react";
import { useI18n } from "../../i18n/index";
import { Button } from "../common/Button";
import { RefreshIcon } from "../file/icons";
import { useLocalIdentityPanel } from "./useLocalIdentityPanel";
import { isSelfNodeLocal } from "../../shared/selfNodeStore";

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
  padding: "10px",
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

const ROLE_COLORS: Record<string, string> = {
  controller: "#2563eb",
  edge: "#7c3aed",
  worker: "#16a34a",
};

export function LocalIdentitySection(): React.ReactElement | null {
  const { t } = useI18n();
  const panel = useLocalIdentityPanel();
  // 远端页面（手机经 nginx 访问主控）不该看到主控进程的本地身份与 127.0.0.1 错误。
  if (!panel.visible || !isSelfNodeLocal()) return null;

  const roleText =
    panel.role === "controller"
      ? t("nodeManager.roleController")
      : panel.role === "edge"
        ? t("nodeManager.roleEdge")
        : panel.role === "worker"
          ? t("nodeManager.workerNode")
          : t("deviceIdentity.unavailable");
  const roleColor = ROLE_COLORS[panel.role] || "var(--border-color)";
  const otherProfiles = panel.profiles.filter((profile) => !profile.active);

  return (
    <div style={SECTION_STYLE}>
      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
        <span style={{ fontSize: 12, fontWeight: 600 }}>{t("deviceIdentity.title")}</span>
        <Button
          variant="ghost"
          disabled={panel.pendingAction !== ""}
          onClick={() => void panel.restart()}
          icon={<RefreshIcon size={13} />}
        >
          {t("deviceIdentity.restart")}
        </Button>
      </div>

      <div style={ROW_STYLE}>
        <span style={META_LABEL_STYLE}>{t("deviceIdentity.current")}</span>
        <span style={{ fontWeight: 600 }}>{panel.profileName || t("deviceIdentity.unavailable")}</span>
        <span
          style={{
            ...TAG_STYLE,
            color: roleColor,
            borderColor: roleColor,
            background: `${roleColor}14`,
          }}
        >
          {roleText}
        </span>
        <span style={TAG_STYLE}>{t("deviceIdentity.active")}</span>
        {panel.explicit ? <span style={TAG_STYLE}>{t("deviceIdentity.explicit")}</span> : null}
        {panel.busy ? (
          <span style={{ ...TAG_STYLE, color: "#dc2626", borderColor: "#dc2626" }}>
            {t("deviceIdentity.busy")}
          </span>
        ) : null}
        {panel.requiresManual ? <span style={TAG_STYLE}>{t("deviceIdentity.restartNeeded")}</span> : null}
      </div>

      {panel.controllerURL ? (
        <div style={{ ...ROW_STYLE, ...META_LABEL_STYLE }}>
          {t("deviceIdentity.controllerUrl", { url: panel.controllerURL })}
        </div>
      ) : null}

      {panel.lastError ? (
        <div style={{ ...ROW_STYLE, color: "#dc2626", overflowWrap: "anywhere" }}>
          {t("deviceIdentity.lastError", { error: panel.lastError })}
        </div>
      ) : null}

      {otherProfiles.length > 0 ? (
        <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
          {otherProfiles.map((profile) => (
            <div key={profile.name} style={ROW_STYLE}>
              <span style={{ minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                {profile.name}
              </span>
              <span style={{ flex: 1 }} />
              <Button
                variant="ghost"
                disabled={panel.switchingDisabled}
                onClick={() => void panel.switchProfile(profile.name)}
              >
                {panel.pendingAction === profile.name ? "…" : t("deviceIdentity.switch")}
              </Button>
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