import React from "react";
import { createPortal } from "react-dom";
import { useApkUpdateCheck } from "../../hooks/useApkUpdateCheck";
import { useNativeShellAppVersion } from "../../hooks/useNativeShellAppVersion";
import { useTestNativeReplyAlert } from "../../hooks/useTestNativeReplyAlert";
import { BRAND } from "../../shared/brand";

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
  const replyAlert = useTestNativeReplyAlert();
  const apkUpdate = useApkUpdateCheck();
  const appVersion = useNativeShellAppVersion();
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
      <p style={{ margin: 0, fontSize: "12px", color: "var(--text-secondary)" }}>{BRAND.name} — {BRAND.tagline}</p>
      <p style={{ margin: 0, fontSize: "11px", color: "var(--text-secondary)" }}>版本：{appVersion || "web"}</p>
      <p style={{ margin: 0, fontSize: "11px" }}><a href="https://github.com/ChanceAroundYou/mindfs" target="_blank" rel="noreferrer" style={{ color: "var(--accent-color)" }}>github.com/ChanceAroundYou/mindfs</a></p>
      {isNativeApp && apkUpdate.supported ? (
        <button type="button" disabled={apkUpdate.busy} onClick={() => { void apkUpdate.run(); }} style={{ border: "1px solid var(--border-color)", background: "var(--accent-color)", color: "#fff", borderRadius: "8px", padding: "6px 12px", cursor: apkUpdate.busy ? "default" : "pointer", fontSize: "12px", marginRight: "8px", alignSelf: "flex-start", opacity: apkUpdate.busy ? 0.7 : 1 }}>
          {apkUpdate.busy ? "检查中…" : "检查更新"}
        </button>
      ) : null}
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
    <div onClick={onClose} style={{ position: "fixed", inset: 0, background: "rgba(0,0,0,0.45)", display: "flex", alignItems: "center", justifyContent: "center", zIndex: 1000 }}>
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