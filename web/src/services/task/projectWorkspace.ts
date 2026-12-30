import type { ProjectPlan } from "../../shared/taskTypes";
import { isSelfNode } from "../../shared/selfNodeStore";
import { protectedFetch } from "../net/api";
import { appURL } from "../net/base";
import { getNodeById, nodeRouteBase } from "../net/nodeRegistry";

// An unresolved explicit node would fall back to the page server in appURL.
// A same-named root there must never receive a different project's request.
export function requireProjectNode(node?: string): string {
  if (!node || node.trim() !== node || (!isSelfNode(node) && !nodeRouteBase(getNodeById(node)))) {
    throw new Error("project node unavailable");
  }
  return node;
}

export type ProjectCall = { id: number; name: string; status: string };
export type ExchangePhase = "queued" | "preparing" | "waiting" | "thinking" | "generating" | "tool" | "awaiting" | "unknown" | "failed";
export type ExchangeFailureCode = "tool_binding" | "prepare_failed" | "send_rejected" | "empty_reply" | "provider_unavailable";
export type Exchange = {
  tools?: ProjectCall[]; id: string; seq: number; body: string; answer?: string; state: string;
  at?: string; answered_at?: string; phase?: ExchangePhase; started_at?: string; failure_code?: ExchangeFailureCode;
};
export type Plan = ProjectPlan;
export type Workspace = Plan & {
  root_id: string;
  project_id?: string;
  session_key?: string;
  stop_message_id?: string;
  /** True when a user reply is active or genuinely queued. Missing on older nodes. */
  reply_pending?: boolean;
  internal_turn?: boolean;
  next_before?: number;
  /** Observed on the active reply only, independently of inbox delivery. */
  activity?: "thinking" | "generating" | "tool" | "awaiting";
  session_status?: Pick<import("../../shared/sessionStatus").SessionStatusExchange,
    "agent" | "model" | "effort" | "fast_service" | "context_window" | "token_usage"> & { compact?: import("../agent/contextSaving").ProjectCompactView };
  version: number;
  token: string;
  enabled: boolean;
  active: boolean;
  ready: boolean;
  managed_tasks?: { task_id: string; review?: { run_id: string; state: string } }[];
  effort?: string;
  fast_service?: "on" | "off";
  agents?: { name: string; default_model_id?: string; supports_fast_service?: boolean; default_fast_service?: "on" | "off"; models: import("../../shared/agentTypes").AgentModelInfo[] | null }[] | null;
  model: string;
  state: string;
  tools?: Record<string, ProjectCall[]>;
  messages: Exchange[] | null;
};
export type WorkspaceAction =
  | { action: "select_agent"; agent: string; model: string; effort?: string; fast_service?: "on" | "off" }
  | { action: "initialize" }
  | { action: "stop"; message_id: string }
  | { action: "message"; body: string; request_id: string };

function endpoint(root: string, node: string, before?: number) {
  if (!root) throw new Error("project required");
  const query = new URLSearchParams({ root_id: root });
  if (before) query.set("before", String(before));
  return appURL("/api/project-workspace", query, requireProjectNode(node));
}

export class WorkspaceAccessError extends Error {
  constructor(readonly reason: "project_origin" | "project_account" | "project_binding") {
    super(reason);
  }
}

export async function fetchWorkspace(root: string, node: string, before?: number): Promise<Workspace> {
  const response = await protectedFetch(endpoint(root, node, before), { cache: "no-store", redirect: "error" });
  if (response.status === 403) {
    const code = (await response.json().catch(() => null))?.code;
    if (code === "project_origin" || code === "project_account" || code === "project_binding") {
      throw new WorkspaceAccessError(code);
    }
  }
  if (!response.ok) throw new Error("workspace unavailable");
  const view = (await response.json()) as Workspace;
  if (view.root_id !== root || !view.token || (view.enabled && (!view.project_id || !Array.isArray(view.messages)))) {
    throw new Error("workspace mismatch");
  }
  return view;
}

export async function updateWorkspace(root: string, node: string, token: string, action: WorkspaceAction) {
  const response = await protectedFetch(endpoint(root, node), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ ...action, token }),
    redirect: "error",
  });
  if (response.status !== 204) throw new Error("workspace update failed");
  return response.headers?.get("X-Project-Message-ID") || "";
}
