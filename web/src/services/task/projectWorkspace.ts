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
  tools?: ProjectCall[]; id: string; seq: number; kind?: "delivery"; body: string; answer?: string; state: string;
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

function endpoint(root: string, node: string, before?: number, since?: string) {
  if (!root) throw new Error("project required");
  const query = new URLSearchParams({ root_id: root });
  if (before) query.set("before", String(before));
  else if (since !== undefined) query.set("since", since);
  return appURL("/api/project-workspace", query, requireProjectNode(node));
}

export class WorkspaceAccessError extends Error {
  constructor(readonly reason: "project_origin" | "project_account" | "project_binding") {
    super(reason);
  }
}

export type WorkspaceSnapshot = { revision: string; view: Workspace };

type WorkspaceDelta = {
  revision: string;
  view?: Workspace;
  runtime?: Partial<Workspace>;
  changed?: Record<number, Exchange>;
};

export function applyWorkspaceDelta(delta: WorkspaceDelta, base?: WorkspaceSnapshot): WorkspaceSnapshot {
  const parts = delta.revision.split(".");
  const previous = base?.revision.split(".") ?? [];
  if (parts.length < 2 || parts.length > 32 || parts.some(part => !/^[a-f0-9]{24}$/.test(part))) {
    throw new Error("invalid workspace revision");
  }
  if (base?.revision === delta.revision) return base;
  const view = delta.view ?? (parts[0] === previous[0] ? base?.view : undefined);
  const runtime = delta.runtime ?? (parts[1] === previous[1] ? base?.view : undefined);
  if (!view || !runtime) throw new Error("workspace delta mismatch");
  const priorMessages = new Map(previous.slice(2).map((revision, index) => [revision, base?.view.messages?.[index]]));
  const messages = parts.slice(2).map((revision, index) => {
    const row = delta.changed?.[index] ?? priorMessages.get(revision);
    if (!row) throw new Error("workspace row missing");
    return row;
  });
  return {
    revision: delta.revision,
    view: {
      ...view,
      next_before: runtime.next_before,
      stop_message_id: runtime.stop_message_id,
      reply_pending: runtime.reply_pending,
      internal_turn: runtime.internal_turn,
      activity: runtime.activity,
      session_status: runtime.session_status,
      tools: runtime.tools,
      messages,
    },
  };
}

export async function fetchWorkspace(root: string, node: string, before?: number): Promise<Workspace> {
  return (await fetchWorkspaceSnapshot(root, node, before)).view;
}

export async function fetchWorkspaceSnapshot(root: string, node: string, before?: number, base?: WorkspaceSnapshot | null): Promise<WorkspaceSnapshot> {
  const response = await protectedFetch(endpoint(root, node, before, base === undefined ? undefined : base?.revision ?? ""), { cache: "no-store", redirect: "error" });
  if (response.status === 204 && base?.revision) return base;
  if (response.status === 403) {
    const code = (await response.json().catch(() => null))?.code;
    if (code === "project_origin" || code === "project_account" || code === "project_binding") {
      throw new WorkspaceAccessError(code);
    }
  }
  if (!response.ok) throw new Error("workspace unavailable");
  const data = (await response.json()) as Workspace | WorkspaceDelta;
  const snapshot = "revision" in data ? applyWorkspaceDelta(data, base ?? undefined) : { revision: "", view: data };
  const { view } = snapshot;
  if (view.root_id !== root || !view.token || (view.enabled && (!view.project_id || !Array.isArray(view.messages)))) {
    throw new Error("workspace mismatch");
  }
  return snapshot;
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
