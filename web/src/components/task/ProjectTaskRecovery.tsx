import { useState } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../../i18n/index";
import type { KanbanTask } from "../../shared/taskTypes";
import { PanelShell, panelButtonStyle, panelInputStyle } from "../shell/PanelShell";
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
        <select style={{ ...panelInputStyle(), width: "100%", minWidth: 0 }} aria-label={t("pr.pickTask")}
          value={task?.id || ""} onChange={event => setSelected(event.target.value)}>
          <option value="">{t("pr.pickTask")}</option>
          {items.map(item => <option key={item.id} value={item.id}>
            {item.name || t("task.defaultTitle")}
          </option>)}
        </select>
        {task && <TaskRecovery key={task.id} root={root} node={node} taskId={task.id} onChanged={onChanged} />}
      </div>
    </PanelShell>, document.body,
  );
}

function TaskRecovery({ root, node, taskId, onChanged }: Pick<Props, "root" | "node" | "onChanged"> & { taskId: string }) {
  const { t } = useI18n();
  return <RecoveryActions {...useTaskRecovery(root, taskId, node, t, onChanged)} />;
}

export function RecoveryActions({ snapshot, error, busy, run, retry, actions }: ReturnType<typeof useTaskRecovery>) {
  const { t } = useI18n();
  if (!snapshot && !error) return <div role="status">{t("common.loading")}</div>;
  const enabled = snapshot?.controls_enabled && snapshot.binding_token;
  return <>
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
