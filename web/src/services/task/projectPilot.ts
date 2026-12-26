import { appURL } from "../net/base";
import { protectedFetch } from "../net/api";
import { requireProjectNode } from "./projectWorkspace";

export type ProjectPilotAction = "initialize" | "propose" | "issue_read" | "freeze" | "switch" | "register" | "revoke" | "rollback";
export type ProjectPilotTarget = { rootId: string; taskId: string; nodeId?: string };
export type TaskProjectPilotPreflight = {
  root_id: string;
  task_id: string;
  binding_state: string;
  owner: string;
  phase: string;
  frozen: boolean;
  generation: number;
  unresolved_claims: number;
  main_same_generation: boolean;
  controls_enabled?: boolean;
  can_initialize?: boolean;
  eligible?: boolean;
  can_propose?: boolean;
  pilot_unavailable?: boolean;
  read_mandate_active?: boolean;
  read_mandate_generation?: number;
  binding_token?: string;
  adapter_ready?: boolean;
  pilot_registered?: boolean;
  pilot_expired?: boolean;
  pilot_occupying_task?: string;
  pilot_renewable?: boolean;
  pilot_reason?: string;
  pilot_expires_at?: string;
};

function pilotURL(target: ProjectPilotTarget, suffix: string): string {
  if (!target.rootId || !target.taskId) throw new Error("invalid pilot target");
  return appURL(`/api/tasks/${encodeURIComponent(target.taskId)}/${suffix}`, new URLSearchParams({ root_id: target.rootId }), requireProjectNode(target.nodeId));
}

function validSnapshot(p: TaskProjectPilotPreflight): boolean {
  return p.controls_enabled === true && typeof p.binding_token === "string" && p.binding_token.trim().length > 0 &&
    Number.isSafeInteger(p.generation) && p.generation >= 0 &&
    Number.isSafeInteger(p.read_mandate_generation) && p.read_mandate_generation! >= 0 &&
    typeof p.read_mandate_active === "boolean" && typeof p.adapter_ready === "boolean" &&
    typeof p.pilot_registered === "boolean" && Number.isSafeInteger(p.unresolved_claims) && p.unresolved_claims >= 0;
}

export function getProjectPilotActions(p: TaskProjectPilotPreflight): ProjectPilotAction[] {
  if (!validSnapshot(p)) return [];
  if (p.binding_state === "none" && p.can_initialize === true && !p.main_same_generation &&
      p.owner === "legacy" && p.phase === "active" && !p.frozen && p.generation === 0 &&
      !p.pilot_registered && p.unresolved_claims === 0) return ["initialize"];
  if (p.binding_state !== "bound" || !p.main_same_generation) return [];
  const actions: ProjectPilotAction[] = [];
  if (!p.read_mandate_active && p.adapter_ready) actions.push("issue_read");
  if (p.pilot_registered) actions.push("revoke");
  if (p.phase === "active" && !p.frozen) {
    if (p.owner === "project" || (p.adapter_ready && p.read_mandate_active)) actions.push("freeze");
    if (p.owner === "project") {
      if (p.pilot_registered && p.eligible && p.can_propose && p.adapter_ready && p.read_mandate_active) actions.push("propose");
      if (((!p.pilot_registered && !p.pilot_occupying_task) || p.pilot_renewable === true) && p.adapter_ready && p.read_mandate_active) actions.push("register");
    }
  } else if (p.phase === "frozen" && p.frozen && p.unresolved_claims === 0) {
    if (p.owner === "legacy" && p.adapter_ready && p.read_mandate_active) actions.push("switch");
    actions.push("rollback");
  }
  return actions;
}

export async function fetchTaskProjectPilot(target: ProjectPilotTarget): Promise<TaskProjectPilotPreflight> {
  const response = await protectedFetch(pilotURL(target, "project-pilot-preflight"), { cache: "no-store", redirect: "error" });
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  const result = await response.json() as TaskProjectPilotPreflight;
  if (result.root_id !== target.rootId || result.task_id !== target.taskId) throw new Error("pilot target mismatch");
  return result;
}

export async function submitTaskProjectPilot(target: ProjectPilotTarget, snapshot: TaskProjectPilotPreflight, action: ProjectPilotAction, instruction?: string): Promise<void> {
  const url = pilotURL(target, "project-pilot");
  if (snapshot.root_id !== target.rootId || snapshot.task_id !== target.taskId || !getProjectPilotActions(snapshot).includes(action)) {
    throw new Error("invalid pilot snapshot");
  }
  if (action === "propose" && !instruction?.trim()) throw new Error("empty pilot instruction");
  const response = await protectedFetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    redirect: "error",
    body: JSON.stringify({ action, instruction: action === "propose" ? instruction?.trim() : undefined, generation: snapshot.generation, read_mandate_generation: snapshot.read_mandate_generation, binding_token: snapshot.binding_token }),
  });
  if (response.status !== 204) throw new Error(`HTTP ${response.status}`);
}
