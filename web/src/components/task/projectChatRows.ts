import type { Exchange, ProjectCall, Workspace } from "../../services/task/projectWorkspace";
import { formatTokenAmount } from "../agent/tokenAmount";

type ProjectRow = {
  role: string;
  seq?: number;
  content?: string;
  timestamp?: string;
  toolCall?: { callId: string; kind: string; title: string; status: string };
};

export function projectRows(msg: Exchange, calls: ProjectCall[] = []): ProjectRow[] {
  if (msg.state === "unverified" || !msg.body.trim()) return [];
  const user = { seq: msg.seq * 2, role: "user", content: msg.body, timestamp: msg.at };
  const rows: ProjectRow[] = [user];
  for (const call of calls) {
    rows.push({
      role: "tool",
      toolCall: {
        callId: "project-" + msg.id + "-" + call.id,
        kind: "project", title: call.name, status: call.status,
      },
    });
  }
  if (msg.answer) rows.push({
    seq: user.seq + 1, role: "assistant", content: msg.answer, timestamp: msg.answered_at,
  });
  return rows;
}

export function projectTurnNotice(msg: Exchange, now = Date.now()) {
  const phase = msg.phase ?? (msg.state === "failed" ? "failed" : undefined);
  if (!phase || msg.answer) return undefined;
  const started = Date.parse(msg.started_at ?? msg.at ?? "");
  const elapsedSeconds = phase !== "failed" && phase !== "unknown" && Number.isFinite(started) ? Math.max(0, Math.floor((now - started) / 1000)) : undefined;
  const key = phase === "unknown" && msg.failure_code === "tool_binding" ? "pr.phase.unknownToolBinding" :
    phase === "unknown" ? "pr.phase.unknownHint" : phase === "failed" ? `pr.phase.failed.${msg.failure_code ?? "other"}` : `pr.phase.${phase}`;
  return { key, elapsedSeconds };
}

// Aggregate input is useful for older turns but cannot stand in for a window.
export function projectInputLabel(status: Workspace["session_status"]) {
  if (status?.context_window?.modelContextWindow && status.context_window.totalTokens) return "";
  const tokens = status?.token_usage?.inputTokens;
  return tokens && tokens > 0 ? formatTokenAmount(tokens).toUpperCase() : "";
}
