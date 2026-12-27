import React, { useState, type CSSProperties } from "react";
import { createPortal } from "react-dom";
import { useSessionMaintenance, type SessionMaintenanceController } from "../../hooks/useSessionMaintenance";
import { useI18n } from "../../i18n/index";
import {
  agentDisplayName, formatMaintenanceBytes, maintenanceCanRescue, maintenanceCapabilities,
  maintenanceReadings, maintenanceReclaim, maintenanceStatus, shortSessionKey, sumRescuePreviews,
  type MaintenanceEntry, type MaintenanceStatus,
} from "../../shared/sessionMaintenance";
import { DisclosureSummary } from "../common/ChevronIcon";
import { PanelShell, panelButtonStyle } from "../shell/PanelShell";

const muted: CSSProperties = { fontSize: 12, color: "var(--text-secondary)" };
const row: CSSProperties = { display: "flex", alignItems: "center", gap: 8, justifyContent: "space-between" };
const actions: CSSProperties = { ...row, flexWrap: "wrap", justifyContent: "flex-end", marginTop: 12 };
const tones: Record<MaintenanceStatus["tone"], string> = {
  bad: "var(--status-bad, #dc2626)",
  warn: "var(--status-warn, #b45309)",
  ok: "var(--status-good, #15803d)",
};

function Action({ kind, children, disabled, ...props }: React.ButtonHTMLAttributes<HTMLButtonElement> & {
  kind?: "primary" | "danger";
}) {
  return (
    <button {...props} type="button" disabled={disabled} style={{
      ...panelButtonStyle(kind ?? "secondary"),
      ...(kind ? {} : { background: "transparent", border: 0, padding: "0 5px", color: "var(--text-secondary)" }),
      minHeight: 34, height: "auto", fontFamily: "inherit", fontSize: 13, fontWeight: kind ? 600 : 500,
      whiteSpace: "normal", opacity: disabled ? 0.55 : 1, cursor: disabled ? "default" : "pointer",
    }}>{children}</button>
  );
}

function SessionIdentity({ entry, control }: { entry: MaintenanceEntry; control: SessionMaintenanceController }) {
  const { t } = useI18n();
  const status = maintenanceStatus(entry, control.target?.running);
  const title = entry.session_name?.trim() || control.target?.sessionName || shortSessionKey(entry.session_key);
  const project = entry.project_name || control.target?.projectName;
  const readings = maintenanceReadings(entry);
  const backup = control.rescueResult?.find(item => item.backup_path)?.backup_path;
  return (
    <details>
      <DisclosureSummary style={{ cursor: "pointer", minHeight: 42 }}>
        <span style={{ flex: 1, minWidth: 0 }}>
          <span style={{ display: "block", fontSize: 15, fontWeight: 600, overflowWrap: "anywhere" }}>{title}</span>
          <span style={muted}>{[project, agentDisplayName(entry.agent)].filter(Boolean).join(" · ")}</span>
        </span>
        <span style={{ ...muted, color: tones[status.tone], maxWidth: "45%" }}>{t(status.key)}</span>
      </DisclosureSummary>
      <dl style={{ ...muted, display: "grid", gridTemplateColumns: "auto minmax(0, 1fr)", gap: "5px 14px", margin: "10px 0 0" }}>
        <dt>{t("sessionMaintenance.identity.number")}</dt>
        <dd style={{ margin: 0, userSelect: "text" }}>{entry.session_key}</dd>
        {readings.map(item => (
          <React.Fragment key={item.key}>
            <dt>{t(item.label)}</dt><dd style={{ margin: 0 }}>{item.value}</dd>
          </React.Fragment>
        ))}
        {backup && <><dt>{t("sessionMaintenance.backup")}</dt><dd style={{ margin: 0 }}>{backup}</dd></>}
      </dl>
    </details>
  );
}

type Confirmation = "images" | "purge" | "restore";

export function MaintenanceBody({ control }: { control: SessionMaintenanceController }) {
  const { t } = useI18n();
  const [confirm, setConfirm] = useState<Confirmation | null>(null);
  const { target, busy, report, error } = control;
  const entry = report?.sessions.find(item => item.session_key === target?.sessionKey);
  const disabled = !!busy;
  const running = !!target?.running;
  const clean = maintenanceReclaim(entry?.bytes ?? 0, control.lastClean);
  const preview = control.rescuePreview && sumRescuePreviews(control.rescuePreview);
  const rescued = control.rescueResult && sumRescuePreviews(control.rescueResult);
  const restored = control.restoreResult;
  const hasItems = preview && (preview.images > 0 || preview.attachments > 0);
  const canRescue = entry && maintenanceCanRescue(entry);
  const hasImages = preview ? preview.images > 0 : !!entry?.image_bytes;
  const hasAttachments = preview ? preview.attachments > 0 : !!entry?.attachment_bytes;
  const hint = hasImages && hasAttachments ? t("sessionMaintenance.rescue.hint")
    : hasImages ? t("sessionMaintenance.rescue.imagesHint") : t("sessionMaintenance.rescue.attachmentsHint");
  const options = entry && maintenanceCapabilities(entry);
  const reason = entry?.error || entry?.unsupported;
  const refresh = () => {
    if (!target || disabled) return;
    setConfirm(null);
    void control.previewRescue(target.sessionKey, target.rootId);
  };

  function confirmAction(action: Confirmation) {
    if (!target || disabled || running) return;
    setConfirm(null);
    const run = action === "restore" ? control.restore : action === "images" ? control.cleanImages : control.purgeEmpty;
    void run(target.sessionKey, target.rootId);
  }

  const confirmation = confirm && (
    <div>
      <div style={muted}>
        {confirm === "restore" ? t("sessionMaintenance.restoreHint") : confirm === "purge"
          ? t("sessionMaintenance.purgeHint") : t("sessionMaintenance.imagesHint")}
      </div>
      <div style={actions}>
        <Action disabled={disabled} onClick={() => setConfirm(null)}>{t("sessionMaintenance.cancel")}</Action>
        <Action kind={confirm === "purge" ? "danger" : "primary"} disabled={disabled || running}
          onClick={() => confirmAction(confirm)}>
          {confirm === "restore" ? t("sessionMaintenance.rescue.confirmRestore")
            : confirm === "images" ? t("sessionMaintenance.confirmCleanImages") : t("sessionMaintenance.confirmPurge")}
        </Action>
      </div>
    </div>
  );

  return (
    <div style={{ display: "grid", gap: 14, padding: "12px 14px 16px", fontSize: 13, lineHeight: 1.5, overflowWrap: "anywhere" }}>
      {entry && !clean.purged && <SessionIdentity entry={entry} control={control} />}
      {clean.purged ? <div role="status">{t("sessionMaintenance.purged")}</div>
        : reason ? <div role="alert">{entry?.error ? t("sessionMaintenance.error", { reason })
          : t("sessionMaintenance.unsupported", { reason })}</div>
        : entry && target ? (
          <>
            <section style={{
              padding: 12, borderRadius: 10,
              background: "color-mix(in srgb, var(--accent-color, #2563eb) 7%, transparent)",
            }}>
              {restored ? (
                <div role="status">{t("sessionMaintenance.rescue.restored", {
                  size: formatMaintenanceBytes(restored.reduce((sum, item) => sum + (item.restored_bytes ?? 0), 0)),
                })}</div>
              ) : rescued ? (
                <>
                  <strong role="status">{t("sessionMaintenance.rescue.done", { size: formatMaintenanceBytes(rescued.reclaimed) })}</strong>
                  {rescued.backupPath && (confirm === "restore" ? confirmation : (
                    <div style={actions}>
                      <Action disabled={disabled || running} onClick={() => setConfirm("restore")}>
                        {t("sessionMaintenance.rescue.restore")}
                      </Action>
                    </div>
                  ))}
                </>
              ) : clean.reclaimed > 0 ? (
                <div role="status">{t("sessionMaintenance.reclaimed", {
                  size: formatMaintenanceBytes(clean.reclaimed), count: clean.removedImages,
                })}</div>
              ) : !canRescue || (preview && !hasItems) ? (
                <div style={{ ...row, flexWrap: "wrap" }}>
                  <span style={muted}>{t("sessionMaintenance.rescue.none")}</span>
                  {preview && canRescue && <Action disabled={disabled} onClick={refresh}>
                    {t("sessionMaintenance.rescue.previewAgain")}
                  </Action>}
                </div>
              ) : (
                <>
                  {preview ? (
                    <div style={{ ...row, flexWrap: "wrap", gap: 4 }}>
                      <strong style={{ fontSize: 16 }}>{t("sessionMaintenance.rescue.reclaim", {
                        size: formatMaintenanceBytes(preview.reclaimed),
                      })}</strong>
                      <span style={muted}>{[
                        preview.images > 0 && t("sessionMaintenance.rescue.images", { count: preview.images }),
                        preview.attachments > 0 && t("sessionMaintenance.rescue.attachments", { count: preview.attachments }),
                      ].filter(Boolean).join(" · ")}</span>
                    </div>
                  ) : <strong style={{ fontSize: 14 }}>{t("sessionMaintenance.rescue.title")}</strong>}
                  <div style={{ ...muted, marginTop: 5 }}>{hint}</div>
                  {preview?.backupPath && <div style={muted}>{t("sessionMaintenance.rescue.backupAvailable")}</div>}
                  {!confirm && <div style={actions}>
                    {preview && (
                      <>
                        <Action disabled={disabled} onClick={control.clearRescuePreview}>{t("sessionMaintenance.cancel")}</Action>
                        <Action disabled={disabled} onClick={refresh} title={t("sessionMaintenance.rescue.previewAgain")}
                          aria-label={t("sessionMaintenance.rescue.previewAgain")}>
                          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor"
                            strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" style={{ verticalAlign: "middle" }}>
                            <path d="M20 10a8 8 0 1 0 0 5M20 4v6h-6" />
                          </svg>
                        </Action>
                      </>
                    )}
                    {!preview ? (
                      <Action kind="primary" disabled={disabled} onClick={refresh}>{t("sessionMaintenance.rescue.preview")}</Action>
                    ) : !running && (
                      <Action kind="primary" disabled={disabled} onClick={() => void control.rescue(target.sessionKey, target.rootId)}>
                        {t("sessionMaintenance.rescue.apply")}
                      </Action>
                    )}
                  </div>}
                </>
              )}
              {running && <div style={{ ...muted, marginTop: 6 }}>{t("sessionMaintenance.runningHint")}</div>}
            </section>

            {!running && !hasItems && !rescued && !restored && options && (options.cleanImages || options.purgeEmpty) && (
              <details onToggle={event => { if (!event.currentTarget.open) setConfirm(null); }}>
                <DisclosureSummary style={{ ...muted, justifyContent: "space-between", cursor: "pointer", minHeight: 32 }}>
                  {t("sessionMaintenance.actions.title")}
                </DisclosureSummary>
                {confirmation || (
                  <div style={{ ...row, flexWrap: "wrap", justifyContent: "flex-start", gap: 14 }}>
                    {options.cleanImages && (
                      <Action disabled={disabled} onClick={() => setConfirm("images")}>{t("sessionMaintenance.cleanImages")}</Action>
                    )}
                    {options.purgeEmpty && (
                      <Action disabled={disabled} onClick={() => setConfirm("purge")}>{t("sessionMaintenance.purgeEmpty")}</Action>
                    )}
                  </div>
                )}
              </details>
            )}
          </>
        ) : !busy && !error && report ? <div role="status">{t("sessionMaintenance.missing")}</div> : null}
      {busy && <div role="status" style={muted}>{t("sessionMaintenance.busy")}</div>}
      {error && <div role="alert" style={{ color: tones.bad }}>{t("sessionMaintenance.failed", { reason: error })}</div>}
    </div>
  );
}

export function SessionMaintenancePanel() {
  const control = useSessionMaintenance();
  const { t } = useI18n();
  if (!control.open) return null;
  return createPortal(
    <PanelShell title={t("sessionMaintenance.title")} width={440} showCloseButton onClose={control.close}>
      <MaintenanceBody key={JSON.stringify([control.target?.nodeId, control.target?.rootId, control.target?.sessionKey])} control={control} />
    </PanelShell>,
    document.body,
  );
}
