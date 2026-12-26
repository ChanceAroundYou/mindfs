import { useI18n } from "../../i18n/index";
import type { ProjectPilotAction, TaskProjectPilotPreflight } from "../../services/task/projectPilot";

export function TaskProjectPilot({ snapshot, error, busy, run, actions }: {
  snapshot: TaskProjectPilotPreflight | null;
  error: string;
  busy: boolean;
  run: (action: ProjectPilotAction) => Promise<void>;
  actions: ProjectPilotAction[];
}) {
  const { t } = useI18n();
  if (!snapshot && !error) return null;
  if (!snapshot?.controls_enabled || !snapshot.binding_token) {
    return error ? <p role="alert">{error}</p> : null;
  }
  return (
    <details data-testid="task-project-pilot">
      <summary>{t("task.pilotTitle")}</summary>
      <p>{t("task.pilotDuration")}</p>
      {!snapshot.adapter_ready && <p>{t("task.pilotNotReady")}</p>}
      <p>{t("task.pilotStatus", { owner: snapshot.owner, phase: snapshot.phase, generation: snapshot.generation, claims: snapshot.unresolved_claims })}</p>
      <p>{t(snapshot.read_mandate_active ? "task.pilotReadActive" : "task.pilotReadInactive")} · {t(snapshot.pilot_registered ? "task.pilotRegistered" : "task.pilotNotRegistered")}</p>
      {error ? <p role="alert">{error}</p> : null}
      <div style={{ display: "flex", flexWrap: "wrap", gap: 6 }}>
        {actions.map((action) => <button key={action} type="button" disabled={busy} onClick={() => void run(action)}>{t(`task.pilotAction.${action}` as any)}</button>)}
      </div>
    </details>
  );
}
