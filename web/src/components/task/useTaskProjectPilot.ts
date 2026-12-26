import { useCallback, useEffect, useRef, useState } from "react";
import { confirmDialog, promptDialog } from "../../services/dialog";
import { fetchTaskProjectPilot, getProjectPilotActions, submitTaskProjectPilot, type ProjectPilotAction, type TaskProjectPilotPreflight } from "../../services/task/projectPilot";

export function useTaskProjectPilot(rootId: string, taskId: string, nodeId: string | undefined, t: (key: any, params?: any) => string) {
  const [snapshot, setSnapshot] = useState<TaskProjectPilotPreflight | null>(null);
  const [submitted, setSubmitted] = useState(false);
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
    setSubmitted(false);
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
      const scope = action === "initialize" ? "task.pilotConfirmInitialize" :
        action === "issue_read" || action === "revoke_read" ? "task.pilotConfirmRead" : "task.pilotConfirm";
      const instruction = action === "propose" ? (await promptDialog({
        message: t("task.pilotProposalPrompt"),
        confirmLabel: t("task.pilotAction.propose"),
      }))?.trim() : undefined;
      const confirmed = action === "propose" ? Boolean(instruction) : await confirmDialog({
        message: t(scope, { action: t(`task.pilotAction.${action}`) }),
        danger: true,
      });
      if (!confirmed || current !== sequence.current) return;
      setError("");
      setSubmitted(false);
      try {
        await submitTaskProjectPilot({ rootId, taskId, nodeId }, snapshot, action, instruction);
        if (current === sequence.current && action === "propose") setSubmitted(true);
      } catch {
        if (current === sequence.current) setError(t("task.pilotActionFailed"));
      } finally {
        // Keep the panel open with controls disabled until the new snapshot arrives.
        if (current === sequence.current) {
          try { await refresh(); } catch { if (sequence.current === current + 1) setError(t("task.pilotRefreshFailed")); }
        }
      }
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };
  const retry = async () => {
    if (inFlight.current) return;
    setError("");
    inFlight.current = true;
    setBusy(true);
    const expected = sequence.current + 1;
    try { await refresh(); } catch {
      if (expected === sequence.current) setError(t("task.pilotRefreshFailed"));
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };
  return { snapshot, error, busy, run, retry, submitted, actions: snapshot ? getProjectPilotActions(snapshot) : [] };
}
