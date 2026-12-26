import { useI18n } from "../../i18n/index";
import type { useTaskProjectPilot } from "./useTaskProjectPilot";

export function TaskProjectPilot({ snapshot, error, busy, run, retry, submitted, actions }: ReturnType<typeof useTaskProjectPilot>) {
  const { t } = useI18n();
  if (!snapshot && !error) return null;
  const enabled = snapshot?.controls_enabled && snapshot.binding_token;
  if (!enabled && !snapshot?.pilot_unavailable && !error) return null;
  const initializing = actions.includes("initialize");
  return (
    <details data-testid="task-project-pilot">
      <summary>{t("task.pilotTitle")}</summary>
      {!enabled && snapshot && <p>{t(snapshot.binding_state === "lost" ? "task.pilotLost" : "task.pilotUnavailable")}</p>}
      {initializing && <p>{t("task.pilotInitializeHelp")}</p>}
      {enabled && snapshot && !initializing && <>
        <p>{t("task.pilotDuration")}</p>
        {snapshot.pilot_registered && snapshot.pilot_expires_at && <p>{t("task.pilotExpiresAt")} <time dateTime={snapshot.pilot_expires_at}>{new Date(snapshot.pilot_expires_at).toLocaleString()}</time></p>}
        {snapshot.pilot_expired && <p role="status">{t(snapshot.pilot_renewable ? "task.pilotExpiredRenewable" : "task.pilotExpiredBlocked")}</p>}
        {!snapshot.pilot_expired && snapshot.pilot_registered && !snapshot.eligible && snapshot.pilot_reason && <p role="status">{snapshot.pilot_reason}</p>}
        {!snapshot.adapter_ready && <p>{t("task.pilotNotReady")}</p>}
        <p>{t("task.pilotStatus", { owner: snapshot.owner, phase: snapshot.phase, generation: snapshot.generation, claims: snapshot.unresolved_claims })}</p>
        {!snapshot.read_mandate_active && (snapshot.read_mandate_generation ?? 0) > 0 && <p role="status">{t("task.pilotReadStale")}</p>}
        <p>{t(snapshot.read_mandate_active ? "task.pilotReadActive" : "task.pilotReadInactive")} · {t(snapshot.pilot_registered ? "task.pilotRegistered" : "task.pilotNotRegistered")}</p>
      </>}
      {submitted && <p role="status">{t("task.pilotSubmitted")}</p>}
      {error ? <p role="alert">{error}</p> : null}
      <div style={{ display: "flex", flexWrap: "wrap", gap: 6 }}>
        {actions.map((action) => <button key={action} type="button" disabled={busy} onClick={() => void run(action)}>{t(`task.pilotAction.${action}` as any)}</button>)}
        <button type="button" disabled={busy} onClick={() => void retry()}>{t("task.pilotRefresh")}</button>
      </div>
    </details>
  );
}
