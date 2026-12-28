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

// The bottom bar owns normal progress. Only delivery issues need a separate notice.
export function projectTurnNotice(msg: Exchange) {
  if (msg.answer) return;
  const phase = msg.phase ?? (msg.state === "failed" ? "failed" : undefined);
  if (phase === "unknown") {
    return { key: msg.failure_code === "tool_binding" ? "pr.phase.unknownToolBinding" : "pr.phase.unknownHint" } as const;
  }
  if (phase === "failed") return { key: `pr.phase.failed.${msg.failure_code ?? "other"}` } as const;
}

// Aggregate input is useful for older turns but cannot stand in for a window.
export function projectInputLabel(status: Workspace["session_status"]) {
  if (status?.context_window?.modelContextWindow && status.context_window.totalTokens) return "";
  const tokens = status?.token_usage?.inputTokens;
  return tokens && tokens > 0 ? formatTokenAmount(tokens).toUpperCase() : "";
}
