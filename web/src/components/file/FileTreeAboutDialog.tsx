import React from "react";
import { createPortal } from "react-dom";
import { useApkUpdateCheck } from "../../hooks/useApkUpdateCheck";
import { useClientUpdates } from "../../hooks/useClientUpdates";
import { useNativeShellAppVersion } from "../../hooks/useNativeShellAppVersion";
import { useShellRefresh } from "../../hooks/useShellRefresh";
import { useTestNativeReplyAlert } from "../../hooks/useTestNativeReplyAlert";
import { useI18n } from "../../i18n/index";
import { Z_LAYER } from "../../shared/layers";
import { BRAND } from "../../shared/brand";
import { AboutClientVersions } from "./AboutClientVersions";

// 从 FileTreeHeaderOverlays 拆出（硬线 500 行）：关于弹窗。
// 内容与样式逐字保留，只把「开/关」交给调用方，渲染位置不变（document.body portal）。
type FileTreeAboutDialogProps = {
  open: boolean;
  isNativeApp?: boolean;
  onClose: () => void;
};

const secondaryButtonStyle: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  background: "transparent",
  color: "var(--text-primary)",
  borderRadius: "8px",
  padding: "6px 12px",
  cursor: "pointer",
  fontSize: "12px",
  marginRight: "8px",
};

/** 设置页内的关于内容；原生壳下保留检查更新、测试提醒与电池设置。 */
export function AboutSettingsSection({ isNativeApp }: { isNativeApp?: boolean }) {
  const { t } = useI18n();
  const replyAlert = useTestNativeReplyAlert();
  const apkUpdate = useApkUpdateCheck();
  const appVersion = useNativeShellAppVersion();
  const shell = useShellRefresh();
  // 安卓应用这一行只在原生壳里出现：Web 页面没有 APK 版本，Android 之外也没有 APK 通道。
  const androidRow = isNativeApp && apkUpdate.supported ? (
    <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
      <span style={{ fontSize: "12px", flex: 1, minWidth: 0 }}>{t("clientUpdate.android")}</span>
      <span style={{ fontSize: "11px", color: "var(--text-secondary)", whiteSpace: "nowrap" }}>
        {appVersion || t("clientUpdate.unknownVersion")}
      </span>
      <button type="button" disabled={apkUpdate.busy} onClick={() => { void apkUpdate.run(); }} style={{ border: "1px solid var(--border-color)", background: "var(--accent-color)", color: "#fff", borderRadius: "8px", padding: "4px 10px", cursor: apkUpdate.busy ? "default" : "pointer", fontSize: "11px", whiteSpace: "nowrap", opacity: apkUpdate.busy ? 0.7 : 1 }}>
        {apkUpdate.busy ? t("clientUpdate.loading") : t("clientUpdate.refresh")}
      </button>
    </div>
  ) : null;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
      <p style={{ margin: 0, fontSize: "12px", color: "var(--text-secondary)" }}>{BRAND.name} — {BRAND.tagline}</p>
      <p style={{ margin: 0, fontSize: "11px", color: "var(--text-secondary)" }}>版本：{appVersion || "web"}</p>
      <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
        <span style={{ fontSize: "11px", color: "var(--text-secondary)", flex: 1, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
          {t("clientUpdate.shellVersion", { bundle: shell.bundle || "—" })}
        </span>
        <button type="button" onClick={shell.refresh} style={{ ...secondaryButtonStyle, marginRight: 0 }} title={t("clientUpdate.forceRefreshHint")}>
          {t("clientUpdate.forceRefresh")}
        </button>
      </div>
      <p style={{ margin: 0, fontSize: "11px" }}><a href="https://github.com/ChanceAroundYou/mindfs" target="_blank" rel="noreferrer" style={{ color: "var(--accent-color)" }}>github.com/ChanceAroundYou/mindfs</a></p>
      <AboutClientVersions android={androidRow} />
      {isNativeApp && replyAlert.supported ? (
        <button type="button" onClick={() => { void replyAlert.run(); }} style={secondaryButtonStyle}>
          测试提醒
        </button>
      ) : null}
      {isNativeApp && replyAlert.supported ? (
        <button type="button" onClick={() => { void replyAlert.openBatterySettings(); }} style={secondaryButtonStyle}>
          系统电池设置
        </button>
      ) : null}
      {isNativeApp && replyAlert.supported && replyAlert.batteryIgnoring === false ? (
        <button type="button" onClick={() => { void replyAlert.requestExemption(); }} style={secondaryButtonStyle}>
          允许后台运行
        </button>
      ) : null}
      {apkUpdate.message || replyAlert.message ? (
        <p style={{ margin: 0, fontSize: "11px", lineHeight: 1.5, color: "var(--text-secondary)", whiteSpace: "pre-wrap" }}>{apkUpdate.message || replyAlert.message}</p>
      ) : null}
    </div>
  );
}

export function FileTreeAboutDialog({ open, isNativeApp, onClose }: FileTreeAboutDialogProps) {
  if (!open) return null;
  return createPortal(
    <div onClick={onClose} style={{ position: "fixed", inset: 0, background: "rgba(0,0,0,0.45)", display: "flex", alignItems: "center", justifyContent: "center", zIndex: Z_LAYER.dialog }}>
      <div onClick={(e) => e.stopPropagation()} style={{ background: "var(--panel-bg)", color: "var(--text-primary)", borderRadius: "12px", padding: "16px", width: "min(360px, 90vw)" }}>
        <h3 style={{ margin: "0 0 8px", fontSize: "14px" }}>关于 {BRAND.name}</h3>
        <div style={{ marginBottom: "12px" }}>
          <AboutSettingsSection isNativeApp={isNativeApp} />
        </div>
        <button type="button" onClick={onClose} style={{ border: "1px solid var(--border-color)", background: "transparent", color: "var(--text-primary)", borderRadius: "8px", padding: "6px 12px", cursor: "pointer", fontSize: "12px" }}>
          关闭
        </button>
      </div>
    </div>
  , document.body);
}