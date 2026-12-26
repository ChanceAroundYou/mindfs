import { controlPath } from "../net/controlPlane";
import { protectedFetch } from "../net/api";
import { isSelfNode } from "../../shared/selfNodeStore";

export type ProjectPilotAction = "issue_read" | "revoke_read" | "freeze" | "switch" | "register" | "revoke" | "rollback";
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
  read_mandate_active?: boolean;
  read_mandate_generation?: number;
  binding_token?: string;
  adapter_ready?: boolean;
  pilot_registered?: boolean;
};

function pilotURL(target: ProjectPilotTarget, suffix: string): string {
  if (!target.rootId || !target.taskId || !isSelfNode(target.nodeId)) throw new Error("invalid local pilot target");
  return controlPath(`/api/tasks/${encodeURIComponent(target.taskId)}/${suffix}`, new URLSearchParams({ root_id: target.rootId }));
}

function validSnapshot(p: TaskProjectPilotPreflight): boolean {
  return p.controls_enabled === true && typeof p.binding_token === "string" && p.binding_token.trim().length > 0 &&
    Number.isSafeInteger(p.generation) && p.generation >= 0 &&
    Number.isSafeInteger(p.read_mandate_generation) && p.read_mandate_generation! >= 0 &&
    typeof p.read_mandate_active === "boolean" && typeof p.adapter_ready === "boolean" &&
    typeof p.pilot_registered === "boolean" && Number.isSafeInteger(p.unresolved_claims) && p.unresolved_claims >= 0;
}

export function getProjectPilotActions(p: TaskProjectPilotPreflight): ProjectPilotAction[] {
  if (!validSnapshot(p) || p.binding_state !== "bound" || !p.main_same_generation) return [];
  const actions: ProjectPilotAction[] = [];
  if (p.read_mandate_active) actions.push("revoke_read");
  else if (p.adapter_ready) actions.push("issue_read");
  if (p.pilot_registered) actions.push("revoke");
  if (p.phase === "active" && !p.frozen) {
    if (p.owner === "project" || (p.adapter_ready && p.read_mandate_active)) actions.push("freeze");
    if (p.owner === "project") {
      if (!p.pilot_registered && p.adapter_ready && p.read_mandate_active) actions.push("register");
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

export async function submitTaskProjectPilot(target: ProjectPilotTarget, snapshot: TaskProjectPilotPreflight, action: ProjectPilotAction): Promise<void> {
  const url = pilotURL(target, "project-pilot");
  if (snapshot.root_id !== target.rootId || snapshot.task_id !== target.taskId || !getProjectPilotActions(snapshot).includes(action)) {
    throw new Error("invalid pilot snapshot");
  }
  const response = await protectedFetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    redirect: "error",
    body: JSON.stringify({ action, generation: snapshot.generation, read_mandate_generation: snapshot.read_mandate_generation, binding_token: snapshot.binding_token }),
  });
  if (response.status !== 204) throw new Error(`HTTP ${response.status}`);
}
