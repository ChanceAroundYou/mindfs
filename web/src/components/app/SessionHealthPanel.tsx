// 会话标题栏 ⋯「会话体检」：只诊断当前会话，不扫描项目或全库。
//
// 这里只渲染与点击；读取与清理全在 useSessionMaintenance，视图不 import services。
// 面板只给当前会话一份读数与状态，具体动作（救援、删空会话、清锁）收在「会话维护」。
import React from "react";
import { createPortal } from "react-dom";
import { useSessionMaintenance } from "../../hooks/useSessionMaintenance";
import { useI18n } from "../../i18n/index";
import {
  SESSION_MAINTENANCE_EVENT,
  agentDisplayName,
  formatMaintenanceBytes,
  maintenanceReadings,
  maintenanceStatus,
  shortSessionKey,
  type MaintenanceStatusTone,
} from "../../shared/sessionMaintenance";
import { PanelShell } from "../shell/PanelShell";

const BUTTON_STYLE: React.CSSProperties = {
  padding: "4px 10px",
  borderRadius: 7,
  border: "1px solid var(--border-color)",
  background: "transparent",
  color: "var(--text-primary, inherit)",
  font: "inherit",
  fontSize: 12,
  cursor: "pointer",
};

const CARD_STYLE: React.CSSProperties = {
  padding: "9px 11px",
  borderRadius: 9,
  border: "1px solid var(--border-color)",
};

const LABEL_STYLE: React.CSSProperties = {
  fontSize: 11,
  color: "var(--text-secondary)",
};

const CHIP_STYLE: React.CSSProperties = {
  display: "inline-flex",
  gap: 6,
  alignItems: "baseline",
  padding: "2px 8px",
  borderRadius: 999,
  border: "1px solid var(--border-color)",
  fontSize: 11,
};

const STATUS_COLORS: Record<MaintenanceStatusTone, string> = {
  bad: "var(--status-bad)",
  warn: "var(--status-warn, #b45309)",
  ok: "var(--status-good, #15803d)",
};

// 面板正文统一内边距：PanelShell 的 body 不带 padding，各面板自己给。
// 14px 与 header/footer 对齐，上下各留一档呼吸位；窄屏下面板宽度 100%，同样适用。
const CONTENT_STYLE: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 10,
  padding: "12px 14px 16px",
};

export function SessionHealthPanel() {
  const control = useSessionMaintenance({ mode: "health" });
  const { t } = useI18n();
  if (!control.open) return null;

  const target = control.target;
  const entry = control.report?.sessions.find((item) => item.session_key === target?.sessionKey);
  const status = entry ? maintenanceStatus(entry, !!target?.running) : null;
  const title = entry?.session_name?.trim() || target?.sessionName?.trim() || shortSessionKey(target?.sessionKey ?? "");
  const busy = control.busy !== null;

  const openMaintenance = () => {
    if (!target?.sessionKey) return;
    window.dispatchEvent(
      new CustomEvent(SESSION_MAINTENANCE_EVENT, {
        detail: {
          sessionKey: target.sessionKey,
          rootId: target.rootId,
          nodeId: target.nodeId,
          agent: entry?.agent ?? target.agent,
          running: target.running,
          projectName: entry?.project_name ?? target.projectName,
          sessionName: entry?.session_name ?? target.sessionName,
        },
      }),
    );
    control.close();
  };

  return createPortal(
    <PanelShell title={t("sessionHealth.title")} width={640} showCloseButton onClose={control.close}>
      <div style={CONTENT_STYLE}>
        <div style={CARD_STYLE}>
          <div style={{ display: "flex", justifyContent: "space-between", gap: 8, alignItems: "start" }}>
            <span style={{ fontSize: 13, fontWeight: 600, overflowWrap: "anywhere" }}>{title}</span>
            {status ? (
              <span style={{ ...CHIP_STYLE, color: STATUS_COLORS[status.tone], borderColor: STATUS_COLORS[status.tone], flexShrink: 0 }}>
                {t(status.key)}
              </span>
            ) : null}
          </div>
          <div style={{ ...LABEL_STYLE, marginTop: 3 }}>
            {[entry?.project_name ?? target?.projectName, agentDisplayName(entry?.agent ?? target?.agent ?? ""), shortSessionKey(target?.sessionKey ?? "")]
              .filter(Boolean)
              .join(" · ")}
          </div>
          {entry ? (
            <div style={{ display: "flex", gap: 6, flexWrap: "wrap", marginTop: 6 }}>
              {maintenanceReadings(entry).map((reading) => (
                <span key={reading.key} style={CHIP_STYLE}>
                  <span style={{ color: "var(--text-secondary)" }}>{t(reading.label)}</span>
                  <span>{reading.value}</span>
                </span>
              ))}
            </div>
          ) : null}
          {entry?.runtime_missing && entry.runtime_path ? (
            <div style={{ ...LABEL_STYLE, marginTop: 6, overflowWrap: "anywhere" }}>
              {t("sessionHealth.runtimeMissing", { path: entry.runtime_path })}
            </div>
          ) : null}
          {entry?.error ? (
            <div role="alert" style={{ ...LABEL_STYLE, marginTop: 6, color: "var(--status-bad)", overflowWrap: "anywhere" }}>
              {entry.error}
            </div>
          ) : null}
          {entry?.unsupported ? (
            <div style={{ ...LABEL_STYLE, marginTop: 6 }}>{entry.unsupported}</div>
          ) : null}
        </div>

        <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
          <button type="button" style={BUTTON_STYLE} disabled={busy} onClick={() => void control.reload()}>
            {t("sessionHealth.reload")}
          </button>
          <button type="button" style={BUTTON_STYLE} disabled={!target?.sessionKey} onClick={openMaintenance}>
            {t("sessionHealth.openMaintenance")}
          </button>
        </div>

        {entry && entry.image_bytes + (entry.attachment_bytes ?? 0) > 0 ? (
          <div style={LABEL_STYLE}>
            {t("sessionHealth.reclaimable", {
              size: formatMaintenanceBytes(entry.image_bytes + (entry.attachment_bytes ?? 0)),
            })}
          </div>
        ) : null}

        {busy ? <div style={{ fontSize: 12, color: "var(--text-secondary)" }}>{t("sessionMaintenance.busy")}</div> : null}
        {control.error ? (
          <div role="alert" style={{ fontSize: 12, color: "var(--status-bad)" }}>
            {t("sessionMaintenance.failed", { reason: control.error })}
          </div>
        ) : null}
      </div>
    </PanelShell>,
    document.body,
  );
}