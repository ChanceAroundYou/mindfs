import { useCallback, useEffect, useRef, useState } from "react";
import { confirmDialog } from "../../services/dialog";
import { fetchTaskProjectPilot, getProjectPilotActions, submitTaskProjectPilot, type ProjectPilotAction, type TaskProjectPilotPreflight } from "../../services/task/projectPilot";

export function useTaskProjectPilot(rootId: string, taskId: string, nodeId: string | undefined, t: (key: any, params?: any) => string) {
  const [snapshot, setSnapshot] = useState<TaskProjectPilotPreflight | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);
  const sequence = useRef(0);
  const refresh = useCallback(async () => {
    const current = ++sequence.current;
    try {
      const next = await fetchTaskProjectPilot({ rootId, taskId, nodeId });
      if (current === sequence.current) setSnapshot(next);
    } catch {
      if (current === sequence.current) setSnapshot(null);
      throw new Error("preflight failed");
    }
  }, [rootId, taskId, nodeId]);

  useEffect(() => {
    setSnapshot(null);
    setError("");
    // The request is local-only and an absent or older server simply leaves the panel hidden.
    void refresh().catch(() => {});
    return () => { sequence.current++; };
  }, [refresh]);

  const run = async (action: ProjectPilotAction) => {
    if (!snapshot || inFlight.current || !getProjectPilotActions(snapshot).includes(action)) return;
    inFlight.current = true;
    setBusy(true);
    try {
      const current = sequence.current;
      const scope = action === "issue_read" || action === "revoke_read" ? "task.pilotConfirmRead" : "task.pilotConfirm";
      const confirmed = await confirmDialog({
        message: t(scope, { action: t(`task.pilotAction.${action}`) }),
        danger: true,
      });
      if (!confirmed || current !== sequence.current) return;
      setError("");
      try {
        await submitTaskProjectPilot({ rootId, taskId, nodeId }, snapshot, action);
      } catch {
        if (current === sequence.current) setError(t("task.pilotActionFailed"));
      } finally {
        // Never retry a write; after either outcome discard stale controls until refreshed.
        if (current === sequence.current) {
          setSnapshot(null);
          try { await refresh(); } catch { if (sequence.current === current + 1) setError(t("task.pilotRefreshFailed")); }
        }
      }
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };
  return { snapshot, error, busy, run, actions: snapshot ? getProjectPilotActions(snapshot) : [] };
}
