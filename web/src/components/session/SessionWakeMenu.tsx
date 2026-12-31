import React, { useState } from "react";
import { useI18n } from "../../i18n";
import { useSessionWake } from "../../hooks/useSessionWake";
import { menuItemStyle } from "../../shared/styles";

export function SessionWakeMenu({ root, sessionKey, nodeId }: { root: string; sessionKey: string; nodeId?: string }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  return <>
    <button type="button" style={menuItemStyle} aria-expanded={open} onClick={() => setOpen(!open)}>{t("sessionWake.title")}</button>
    {open && <WakeDetails root={root} sessionKey={sessionKey} nodeId={nodeId} />}
  </>;
}

function WakeDetails({ root, sessionKey, nodeId }: { root: string; sessionKey: string; nodeId?: string }) {
  const { t } = useI18n();
  const { wake, loading, busy, error, cancel } = useSessionWake(root, sessionKey, nodeId);
  const status = wake && ({
    waiting: t("sessionWake.waiting"), submitted: t("sessionWake.submitted"),
    completed: t("sessionWake.completed"), failed: t("sessionWake.failed"),
    unknown: t("sessionWake.unknown"), cancelled: t("sessionWake.cancelled"),
  }[wake.status] || wake.status);
  return <div style={{ padding: "6px 8px", fontSize: 12, lineHeight: 1.5, overflowWrap: "anywhere", color: "var(--text-secondary)" }}>
    {loading ? t("sessionWake.loading") : wake ? <>
      <div>{new Date(wake.due_at).toLocaleString()}</div>
      <div style={{ whiteSpace: "pre-wrap", color: "var(--text-primary)" }}>{wake.prompt}</div>
      <div>{status}</div>
      {wake.error && <div>{wake.error}</div>}
      {wake.status === "waiting" && <button type="button" disabled={busy} onClick={() => void cancel(wake.id)}>{busy ? t("sessionWake.cancelling") : t("sessionWake.cancel")}</button>}
    </> : !error && t("sessionWake.empty")}
    {error && <div role="alert">{t("sessionWake.error")}: {error}</div>}
  </div>;
}
