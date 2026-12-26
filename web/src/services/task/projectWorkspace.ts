import { isSelfNode } from "../../shared/selfNodeStore";
import { protectedFetch } from "../net/api";
import { controlPath } from "../net/controlPlane";

export type Exchange = { id: string; seq: number; body: string; answer?: string; state: string; at?: string };
export type Plan = { goal: string; stage: string; roadmap: string };
export type Workspace = Plan & {
  root_id: string;
  project_id?: string;
  version: number;
  token: string;
  enabled: boolean;
  active: boolean;
  ready: boolean;
  revocable: boolean;
  use_router: boolean;
  occupied: boolean;
  pilot_task?: string;
  model: string;
  state: string;
  messages: Exchange[] | null;
};
export type WorkspaceAction =
  | { action: "initialize" | "issue_read" | "revoke_read" }
  | { action: "default"; use_router: boolean }
  | ({ action: "save" } & Plan)
  | { action: "message"; body: string; request_id: string };

function endpoint(root: string, node: string, before?: number) {
  if (!root || !isSelfNode(node)) throw new Error("local project required");
  const query = new URLSearchParams({ root_id: root });
  if (before) query.set("before", String(before));
  return controlPath("/api/project-workspace", query);
}

export async function fetchWorkspace(root: string, node: string, before?: number): Promise<Workspace> {
  const response = await protectedFetch(endpoint(root, node, before), { cache: "no-store", redirect: "error" });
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
}
