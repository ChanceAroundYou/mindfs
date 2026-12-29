import type { BeginFinishResponse } from "../services/task/worktree";

export function finishWorktreeMessage(res: BeginFinishResponse, t: (key: any, params?: any) => string): string | null {
  if (res.action === "teardown") return null;
  if (res.action === "session_running") return t("task.finishWorktreeSessionRunning");
  const reason = res.plan?.reason?.trim();
  const files = res.plan?.files?.filter(Boolean) || [];
  const line = reason && files.length ? `${t("task.finishWorktreePlanFiles", { files: files.join(", ") })} — ${reason}` : reason;
  return line ? `${t("task.finishWorktreeStarted")} — ${line}` : t("task.finishWorktreeStarted");
}
