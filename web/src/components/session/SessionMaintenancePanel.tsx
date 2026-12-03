// 会话标题栏 ⋯「会话维护」对应的面板。
//
// 只做无损维护：诊断、救援（图片/超长附件正文换占位，写入前留 .bak）、清陈旧锁、
// 删空会话。不做思考剥离、工具结果截断或任何对话正文改写。这里只渲染与点击，
// 请求与状态在 useSessionMaintenance；fixed 浮层必须 portal 到 body，否则被主区
// contain: paint 顶偏。
import React, { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useSessionMaintenance } from "../../hooks/useSessionMaintenance";
import { useI18n } from "../../i18n/index";
import {
  SESSION_MAINTENANCE_EVENT,
  actionableMaintenanceGroups,
  agentDisplayName,
  formatMaintenanceBytes,
  maintenanceCanRescue,
  maintenanceReadings,
  maintenanceReclaim,
  maintenanceStatus,
  shortSessionKey,
  sumRescuePreviews,
  type MaintenanceEntry,
  type MaintenanceStatus,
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

const PRIMARY_BUTTON_STYLE: React.CSSProperties = {
  ...BUTTON_STYLE,
  background: "var(--accent-color, #2563eb)",
  borderColor: "var(--accent-color, #2563eb)",
  color: "#fff",
};

const CARD_STYLE: React.CSSProperties = {
  padding: "10px 12px",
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
  padding: "3px 8px",
  borderRadius: 999,
  border: "1px solid var(--border-color)",
  fontSize: 11,
};

const STATUS_TONES: Record<MaintenanceStatus["tone"], string> = {
  bad: "var(--status-bad)",
  warn: "var(--status-warn, #b45309)",
  ok: "var(--status-good, #15803d)",
};

function StatusChip({ status }: { status: MaintenanceStatus }) {
  const { t } = useI18n();
  return (
    <span style={{ ...CHIP_STYLE, color: STATUS_TONES[status.tone], borderColor: STATUS_TONES[status.tone] }}>
      {t(status.key)}
    </span>
  );
}

function SessionIdentity({ entry, running }: { entry: MaintenanceEntry; running: boolean }) {
  const { t } = useI18n();
  const status = maintenanceStatus(entry, running);
  const title = entry.session_name?.trim() || shortSessionKey(entry.session_key);
  return (
    <div style={CARD_STYLE}>
      <div style={{ display: "flex", justifyContent: "space-between", gap: 10, alignItems: "start" }}>
        <div style={{ minWidth: 0 }}>
          <div style={{ fontSize: 15, fontWeight: 600, overflowWrap: "anywhere" }}>{title}</div>
          <div style={{ ...LABEL_STYLE, marginTop: 2 }}>{entry.project_name || "—"}</div>
        </div>
        <StatusChip status={status} />
      </div>
      <div
        style={{
          display: "grid",
          gridTemplateColumns: "auto minmax(0, 1fr)",
          gap: "5px 12px",
          marginTop: 10,
          fontSize: 12,
        }}
      >
        <span style={LABEL_STYLE}>{t("sessionMaintenance.identity.number")}</span>
        <code style={{ fontSize: 11, overflowWrap: "anywhere" }} title={entry.session_key}>
          {shortSessionKey(entry.session_key)}
        </code>
        <span style={LABEL_STYLE}>{t("sessionMaintenance.identity.source")}</span>
        <span>{agentDisplayName(entry.agent)}</span>
      </div>
      <div style={{ display: "flex", gap: 6, flexWrap: "wrap", marginTop: 10 }}>
        {maintenanceReadings(entry).map((reading) => (
          <span key={reading.key} style={CHIP_STYLE}>
            <span style={{ color: "var(--text-secondary)" }}>{t(reading.label)}</span>
            <span>{reading.value}</span>
          </span>
        ))}
      </div>
      {entry.unsupported ? (
        <div style={{ ...LABEL_STYLE, marginTop: 8 }}>
          {t("sessionMaintenance.unsupported", { reason: entry.unsupported })}
        </div>
      ) : null}
      {entry.error ? (
        <div style={{ ...LABEL_STYLE, marginTop: 8, color: "var(--status-bad)" }}>
          {t("sessionMaintenance.error", { reason: entry.error })}
        </div>
      ) : null}
    </div>
  );
}

function OtherSessionRow({ entry, onOpen }: { entry: MaintenanceEntry; onOpen: () => void }) {
  const { t } = useI18n();
  const status = maintenanceStatus(entry);
  const title = entry.session_name?.trim() || shortSessionKey(entry.session_key);
  return (
    <button
      type="button"
      style={{
        ...CARD_STYLE,
        width: "100%",
        textAlign: "left",
        background: "transparent",
        color: "inherit",
        font: "inherit",
        cursor: "pointer",
        marginBottom: 6,
      }}
      onClick={onOpen}
      aria-label={t("sessionHealth.openDetail")}
    >
      <div style={{ display: "flex", justifyContent: "space-between", gap: 8 }}>
        <span style={{ fontSize: 12, fontWeight: 600, overflowWrap: "anywhere" }}>{title}</span>
        <StatusChip status={status} />
      </div>
      <div style={{ ...LABEL_STYLE, marginTop: 2 }}>
        {[entry.project_name, agentDisplayName(entry.agent), shortSessionKey(entry.session_key)]
          .filter(Boolean)
          .join(" · ")}
      </div>
      <div style={{ display: "flex", gap: 6, flexWrap: "wrap", marginTop: 6 }}>
        {maintenanceReadings(entry).map((reading) => (
          <span key={reading.key} style={CHIP_STYLE}>
            <span style={{ color: "var(--text-secondary)" }}>{t(reading.label)}</span>
            <span>{reading.value}</span>
          </span>
        ))}
      </div>
    </button>
  );
}

export function SessionMaintenancePanel() {
  const control = useSessionMaintenance({ mode: "session" });
  const { t } = useI18n();
  const [confirmImages, setConfirmImages] = useState(false);
  const [confirmPurge, setConfirmPurge] = useState(false);
  const [confirmRestore, setConfirmRestore] = useState(false);

  const sessionKey = control.target?.sessionKey;
  useEffect(() => {
    setConfirmImages(false);
    setConfirmPurge(false);
    setConfirmRestore(false);
  }, [sessionKey]);

  if (!control.open) return null;

  const entry = control.report?.sessions.find((item) => item.session_key === sessionKey);
  const otherGroups = actionableMaintenanceGroups(control.report)
    .map((group) => ({
      ...group,
      entries: group.entries.filter((item) => item.session_key !== sessionKey),
    }))
    .filter((group) => group.entries.length > 0);
  const otherCount = otherGroups.reduce((sum, group) => sum + group.entries.length, 0);
  const capabilities = entry
    ? { cleanImages: !entry.error && !entry.unsupported && entry.image_bytes > 0, purgeEmpty: !entry.error && !entry.unsupported }
    : null;
  const canRescue = entry ? maintenanceCanRescue(entry) : false;
  const reclaim = entry ? maintenanceReclaim(entry.bytes, control.lastClean) : null;
  const previewTotals = control.rescuePreview ? sumRescuePreviews(control.rescuePreview) : null;
  const rescuedTotals = control.rescueResult ? sumRescuePreviews(control.rescueResult) : null;
  const busy = control.busy !== null;

  const openEntry = (item: MaintenanceEntry) => {
    window.dispatchEvent(
      new CustomEvent(SESSION_MAINTENANCE_EVENT, {
        detail: {
          sessionKey: item.session_key,
          rootId: item.root_id ?? control.target?.rootId,
          nodeId: control.target?.nodeId,
          agent: item.agent,
        },
      }),
    );
  };

  return createPortal(
    <PanelShell title={t("sessionMaintenance.title")} width={680} showCloseButton onClose={control.close}>
      <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
        <div style={{ fontSize: 12, color: "var(--text-secondary)" }}>{t("sessionMaintenance.hint")}</div>

        {entry ? <SessionIdentity entry={entry} running={!!control.target?.running} /> : null}

        {entry ? (
          <section style={CARD_STYLE}>
            <div style={{ display: "flex", justifyContent: "space-between", gap: 8, alignItems: "baseline" }}>
              <h3 style={{ fontSize: 13, margin: 0 }}>{t("sessionMaintenance.rescue.title")}</h3>
              {reclaim && reclaim.reclaimed > 0 ? (
                <span style={LABEL_STYLE}>
                  {t("sessionMaintenance.reclaimed", {
                    size: formatMaintenanceBytes(reclaim.reclaimed),
                    count: reclaim.removedImages,
                  })}
                </span>
              ) : null}
            </div>
            <div style={{ ...LABEL_STYLE, marginTop: 4 }}>{t("sessionMaintenance.rescue.hint")}</div>

            {!canRescue ? (
              <div style={{ ...LABEL_STYLE, marginTop: 8 }}>{t("sessionMaintenance.rescue.none")}</div>
            ) : null}

            {canRescue && !control.rescuePreview && !control.rescueResult ? (
              <button
                type="button"
                style={{ ...PRIMARY_BUTTON_STYLE, marginTop: 8 }}
                disabled={busy}
                onClick={() => void control.previewRescue(sessionKey ?? "", control.target?.rootId)}
              >
                {t("sessionMaintenance.rescue.preview")}
              </button>
            ) : null}

            {previewTotals ? (
              <div style={{ marginTop: 8 }}>
                <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                  {previewTotals.images > 0 ? (
                    <span style={CHIP_STYLE}>
                      {t("sessionMaintenance.rescue.images", {
                        count: previewTotals.images,
                        size: formatMaintenanceBytes(previewTotals.imageBytes),
                      })}
                    </span>
                  ) : null}
                  {previewTotals.attachments > 0 ? (
                    <span style={CHIP_STYLE}>
                      {t("sessionMaintenance.rescue.attachments", {
                        count: previewTotals.attachments,
                        size: formatMaintenanceBytes(previewTotals.attachmentBytes),
                      })}
                    </span>
                  ) : null}
                  <span style={CHIP_STYLE}>
                    {t("sessionMaintenance.rescue.reclaim", {
                      size: formatMaintenanceBytes(previewTotals.reclaimed),
                    })}
                  </span>
                </div>
                {previewTotals.images === 0 && previewTotals.attachments === 0 ? (
                  <div style={{ ...LABEL_STYLE, marginTop: 6 }}>{t("sessionMaintenance.rescue.none")}</div>
                ) : (
                  <div style={{ display: "flex", gap: 6, flexWrap: "wrap", marginTop: 8 }}>
                    <button
                      type="button"
                      style={PRIMARY_BUTTON_STYLE}
                      disabled={busy || control.target?.running}
                      onClick={() => void control.rescue(sessionKey ?? "", control.target?.rootId)}
                    >
                      {t("sessionMaintenance.rescue.apply")}
                    </button>
                    <button
                      type="button"
                      style={BUTTON_STYLE}
                      disabled={busy}
                      onClick={() => void control.previewRescue(sessionKey ?? "", control.target?.rootId)}
                    >
                      {t("sessionMaintenance.rescue.previewAgain")}
                    </button>
                    <button type="button" style={BUTTON_STYLE} onClick={() => control.clearRescuePreview()}>
                      {t("sessionMaintenance.cancel")}
                    </button>
                  </div>
                )}
              </div>
            ) : null}

            {rescuedTotals ? (
              <div style={{ marginTop: 8, fontSize: 12 }}>
                <div>
                  {t("sessionMaintenance.rescue.done", {
                    size: formatMaintenanceBytes(rescuedTotals.reclaimed),
                    backup: rescuedTotals.backupPath?.split("/").pop() ?? "—",
                  })}
                </div>
                {!confirmRestore ? (
                  <button
                    type="button"
                    style={{ ...BUTTON_STYLE, marginTop: 6 }}
                    disabled={busy}
                    onClick={() => setConfirmRestore(true)}
                  >
                    {t("sessionMaintenance.rescue.restore")}
                  </button>
                ) : (
                  <div style={{ display: "flex", gap: 6, marginTop: 6 }}>
                    <button
                      type="button"
                      style={BUTTON_STYLE}
                      disabled={busy || control.target?.running}
                      onClick={() => {
                        setConfirmRestore(false);
                        void control.restore(sessionKey ?? "", control.target?.rootId);
                      }}
                    >
                      {t("sessionMaintenance.rescue.confirmRestore")}
                    </button>
                    <button type="button" style={BUTTON_STYLE} onClick={() => setConfirmRestore(false)}>
                      {t("sessionMaintenance.cancel")}
                    </button>
                  </div>
                )}
              </div>
            ) : null}

            {control.restoreResult ? (
              <div style={{ marginTop: 8, fontSize: 12 }}>
                {t("sessionMaintenance.rescue.restored", {
                  size: formatMaintenanceBytes(
                    control.restoreResult.reduce((sum, item) => sum + (item.restored_bytes ?? 0), 0),
                  ),
                })}
              </div>
            ) : null}

            {!control.rescueResult && control.rescuePreview?.some((item) => item.backup_path) ? (
              <div style={{ ...LABEL_STYLE, marginTop: 8 }}>{t("sessionMaintenance.rescue.backupAvailable")}</div>
            ) : null}
          </section>
        ) : null}

        {entry ? (
          <details style={CARD_STYLE}>
            <summary style={{ cursor: "pointer", fontSize: 13, fontWeight: 600 }}>
              {t("sessionMaintenance.actions.title")}
            </summary>
            <div style={{ display: "flex", gap: 6, flexWrap: "wrap", marginTop: 10 }}>
              {capabilities?.cleanImages ? (
                !confirmImages ? (
                  <button type="button" style={BUTTON_STYLE} disabled={busy} onClick={() => setConfirmImages(true)}>
                    {t("sessionMaintenance.cleanImages")}
                  </button>
                ) : (
                  <>
                    <button
                      type="button"
                      style={BUTTON_STYLE}
                      disabled={busy}
                      onClick={() => {
                        setConfirmImages(false);
                        void control.cleanImages(sessionKey ?? "", control.target?.rootId);
                      }}
                    >
                      {t("sessionMaintenance.confirmCleanImages")}
                    </button>
                    <button type="button" style={BUTTON_STYLE} onClick={() => setConfirmImages(false)}>
                      {t("sessionMaintenance.cancel")}
                    </button>
                  </>
                )
              ) : null}
              {capabilities?.purgeEmpty ? (
                !confirmPurge ? (
                  <button type="button" style={BUTTON_STYLE} disabled={busy} onClick={() => setConfirmPurge(true)}>
                    {t("sessionMaintenance.purgeEmpty")}
                  </button>
                ) : (
                  <>
                    <button
                      type="button"
                      style={BUTTON_STYLE}
                      disabled={busy}
                      onClick={() => {
                        setConfirmPurge(false);
                        void control.purgeEmpty(sessionKey ?? "", control.target?.rootId);
                      }}
                    >
                      {t("sessionMaintenance.confirmPurge")}
                    </button>
                    <button type="button" style={BUTTON_STYLE} onClick={() => setConfirmPurge(false)}>
                      {t("sessionMaintenance.cancel")}
                    </button>
                  </>
                )
              ) : null}
            </div>
            {control.report?.stale_locks?.length ? (
              <div style={{ marginTop: 10 }}>
                <div style={{ fontSize: 12 }}>
                  {t("sessionMaintenance.locks", { count: control.report.stale_locks.length })}
                </div>
                <button
                  type="button"
                  style={{ ...BUTTON_STYLE, marginTop: 6 }}
                  disabled={busy}
                  onClick={() => void control.cleanLocks()}
                >
                  {t("sessionMaintenance.cleanLocks")}
                </button>
              </div>
            ) : null}
            {control.lockResult ? (
              <div style={{ fontSize: 12, marginTop: 6 }}>
                {t("sessionMaintenance.lockResult", {
                  removed: control.lockResult.removed?.length ?? 0,
                  failed: control.lockResult.failed?.length ?? 0,
                })}
              </div>
            ) : null}
          </details>
        ) : null}

        {control.report ? (
          <div style={{ fontSize: 12, color: "var(--text-secondary)" }}>
            {t("sessionMaintenance.scanned", { count: control.report.scanned })}
          </div>
        ) : null}

        {otherCount > 0 ? (
          <details style={CARD_STYLE}>
            <summary style={{ cursor: "pointer", fontSize: 13, fontWeight: 600 }}>
              {t("sessionMaintenance.others", { count: otherCount })}
            </summary>
            <div style={{ marginTop: 8 }}>
              {otherGroups.map((group) => (
                <section key={group.key}>
                  <h4 style={{ fontSize: 12, margin: "0 0 6px", color: "var(--text-secondary)" }}>
                    {t(group.label)} · {group.entries.length}
                  </h4>
                  {group.entries.map((item) => (
                    <OtherSessionRow
                      key={`${item.root_id ?? ""}:${item.session_key}`}
                      entry={item}
                      onOpen={() => openEntry(item)}
                    />
                  ))}
                </section>
              ))}
            </div>
          </details>
        ) : control.report ? (
          <div style={{ fontSize: 12, color: "var(--text-secondary)" }}>
            {t("sessionMaintenance.othersNone")}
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