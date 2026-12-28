import { useState } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../../i18n/index";
import type { KanbanTask } from "../../shared/taskTypes";
import { recoveryMessages, recoveryText } from "../../i18n/locales/projectAcceptanceRecovery";
import { Select } from "../common/Select";
import { PanelShell, panelButtonStyle, panelSurfaceStyle } from "../shell/PanelShell";
import { useTaskRecovery } from "./useTaskRecovery";

type Props = {
  root: string;
  node: string;
  tasks: KanbanTask[];
  initialTaskId?: string;
  close: () => void;
  onChanged: () => void;
};

export function ProjectTaskRecovery({ root, node, tasks, initialTaskId = "", close, onChanged }: Props) {
  const { t } = useI18n();
  const [selected, setSelected] = useState(initialTaskId);
  const items = tasks.filter(task => task.root_id === root && !task.archived_at && (!task._nodeId || task._nodeId === node));
  const task = items.find(item => item.id === selected);
  return createPortal(
    <PanelShell title={t("pr.recovery")} width={420} onClose={close} showCloseButton>
      <div style={{ display: "grid", gap: 12, padding: 14, fontSize: 13, lineHeight: 1.6 }}>
        <Select
          size="panel"
          ariaLabel={t("pr.pickTask")}
          value={task?.id || ""}
          onChange={setSelected}
          options={[
            { value: "", label: t("pr.pickTask") },
            ...items.map(item => ({ value: item.id, label: item.name || t("task.defaultTitle") })),
          ]}
        />
        {task && <TaskRecovery key={JSON.stringify([node, root, task.id, task.runflow_id, task.status])} root={root} node={node} taskId={task.id} runId={task.runflow_id} onChanged={onChanged} />}
      </div>
    </PanelShell>, document.body,
  );
}

function TaskRecovery({ root, node, taskId, runId, onChanged }: Pick<Props, "root" | "node" | "onChanged"> & { taskId: string; runId?: string }) {
  const { t } = useI18n();
  return <RecoveryActions runId={runId} {...useTaskRecovery(root, taskId, node, t, onChanged)} />;
}

export function RecoveryActions({ snapshot, error, busy, run, retry, actions, runId }: ReturnType<typeof useTaskRecovery> & { runId?: string }) {
  const { t } = useI18n();
  if (!snapshot && !error) return <div role="status">{t("common.loading")}</div>;
  const enabled = snapshot?.controls_enabled && snapshot.binding_token;
  return <>
    {snapshot?.recovery && <AcceptanceStatus snapshot={snapshot} runId={runId} busy={busy} refresh={retry} />}
    {snapshot && !enabled && <div>{t(snapshot.binding_state === "lost" ? "task.pilotLost" : "task.pilotUnavailable")}</div>}
    {enabled && snapshot && <>
      <div role="status">
        {t(snapshot.frozen ? "pr.frozen" : snapshot.owner === "project" ? "pr.managed" : "pr.unmanaged")}
        {snapshot.unresolved_claims > 0 && <div>{t("pr.inProgress", { count: snapshot.unresolved_claims })}</div>}
        {!snapshot.adapter_ready && <div>{t("task.pilotNotReady")}</div>}
        {snapshot.pilot_expired && <div>{t(snapshot.pilot_renewable ? "task.pilotExpiredRenewable" : "task.pilotExpiredBlocked")}</div>}
        {snapshot.pilot_registered && !snapshot.pilot_expired && !snapshot.eligible && <div>{t("task.pilotUnavailable")}</div>}
      </div>
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
        {actions.map(action => <button key={action} type="button" disabled={busy}
          style={panelButtonStyle(action === "revoke" ? "danger" : "secondary")}
          onClick={() => void run(action)}>{t(`task.pilotAction.${action}` as const)}</button>)}
      </div>
    </>}
    {error && <div role="alert">{error}</div>}
    {!snapshot && error && <button type="button" disabled={busy} style={panelButtonStyle("secondary")} onClick={() => void retry()}>{t("common.retry")}</button>}
  </>;
}

type Recovery = ReturnType<typeof useTaskRecovery>;

function AcceptanceStatus({ snapshot, runId, busy, refresh }: {
  snapshot: NonNullable<Recovery["snapshot"]>;
  runId?: string;
  busy: boolean;
  refresh: Recovery["retry"];
}) {
  const { t, locale } = useI18n();
  const info = snapshot.recovery;
  const text = info && recoveryText(locale, info.state);
  if (!info || !text || info.task_id !== snapshot.task_id || typeof info.run_id !== "string" ||
      typeof info.state !== "string" ||
      (info.action_id != null && typeof info.action_id !== "string")) return null;
  const noReview = info.review_absent === true && !!info.run_id && !info.action_id &&
    ["ready", "auto_register", "review_stale", "scope_conflict", "evidence_missing", "completion_blocked"].includes(info.state);
  const needsAction = !noReview && !["review_not_requested", "archived", "completed", "cancelled", "unavailable"].includes(info.state);
  const mismatch = (runId != null && runId !== info.run_id) || (needsAction && !info.action_id?.trim());
  const [title, help] = mismatch ? recoveryMessages[locale].unavailable : text;
  return <section style={{ ...panelSurfaceStyle(), display: "grid", gap: 8, minWidth: 0, overflowWrap: "anywhere" }}>
    <div role="status">
      <strong>{title}</strong>
      <div>{help}</div>
    </div>
    {!mismatch && <code style={{ fontSize: 11, whiteSpace: "pre-wrap", userSelect: "all", color: "var(--text-secondary)" }}>
      {[`task_id=${info.task_id}`, `run_id=${info.run_id}`, info.action_id && `action_id=${info.action_id}`].filter(Boolean).join("\n")}
    </code>}
    <button type="button" style={{ ...panelButtonStyle("secondary"), justifySelf: "start" }}
      disabled={busy} onClick={() => void refresh()}>{t("common.refresh")}</button>
  </section>;
}
