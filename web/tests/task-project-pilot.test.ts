import { describe, expect, it, vi } from "vitest";
import {
  fetchTaskProjectPilot,
  getProjectPilotActions,
  submitTaskProjectPilot,
  type TaskProjectPilotPreflight,
} from "../src/services/task/projectPilot";

vi.mock("../src/services/net/api", () => ({
  protectedFetch: (...args: unknown[]) => fetch(...args as Parameters<typeof fetch>),
}));

const target = { rootId: "root &1", taskId: "task/1", nodeId: "local" };
const ready: TaskProjectPilotPreflight = {
  root_id: target.rootId, task_id: target.taskId, binding_state: "bound",
  owner: "legacy", phase: "active", frozen: false, generation: 2,
  unresolved_claims: 0, main_same_generation: true, controls_enabled: true,
  binding_token: "binding-token", read_mandate_generation: 4,
  read_mandate_active: false, adapter_ready: true, pilot_registered: false,
};

describe("local task project pilot", () => {
  it("requires server controls, a binding token and verified generations", () => {
    expect(getProjectPilotActions({ ...ready, controls_enabled: false })).toEqual([]);
    expect(getProjectPilotActions({ ...ready, binding_token: undefined })).toEqual([]);
    expect(getProjectPilotActions({ ...ready, read_mandate_generation: undefined })).toEqual([]);
    expect(getProjectPilotActions(ready)).toEqual(["issue_read"]);
  });

  it("gates changes by readiness, owner, freeze and unresolved claims", () => {
    const frozen = { ...ready, phase: "frozen", frozen: true, read_mandate_active: true };
    expect(getProjectPilotActions(frozen)).toEqual(["revoke_read", "switch", "rollback"]);
    expect(getProjectPilotActions({ ...frozen, unresolved_claims: 1 })).toEqual(["revoke_read"]);
    expect(getProjectPilotActions({ ...frozen, adapter_ready: false })).toEqual(["revoke_read", "rollback"]);
    const project = { ...ready, owner: "project", read_mandate_active: true };
    expect(getProjectPilotActions(project)).toEqual(["revoke_read", "freeze", "register"]);
    expect(getProjectPilotActions({ ...project, pilot_registered: true })).toEqual(["revoke_read", "revoke", "freeze"]);
  });

  it("posts scoped snapshot values once and rejects cross-node requests", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetchMock);
    try {
      await submitTaskProjectPilot(target, { ...ready, read_mandate_active: true }, "freeze");
      expect(fetchMock).toHaveBeenCalledOnce();
      const [url, request] = fetchMock.mock.calls[0];
      expect(url).toBe("/api/tasks/task%2F1/project-pilot?root_id=root+%261");
      expect(request.method).toBe("POST");
      expect(request.redirect).toBe("error");
      expect(JSON.parse(request.body)).toEqual({
        action: "freeze", generation: 2, read_mandate_generation: 4, binding_token: "binding-token",
      });
      await expect(submitTaskProjectPilot({ ...target, nodeId: "foreign" }, { ...ready, read_mandate_active: true }, "freeze")).rejects.toThrow();
      await expect(fetchTaskProjectPilot({ ...target, nodeId: "foreign" })).rejects.toThrow();
      await expect(submitTaskProjectPilot({ ...target, taskId: "other" }, { ...ready, read_mandate_active: true }, "freeze")).rejects.toThrow();
      expect(fetchMock).toHaveBeenCalledOnce();
    } finally {
      vi.unstubAllGlobals();
    }
  });
});

it("reports a failed write without retrying it", async () => {
  const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 409 }));
  vi.stubGlobal("fetch", fetchMock);
  try {
    await expect(submitTaskProjectPilot(target, { ...ready, read_mandate_active: true }, "freeze")).rejects.toThrow("HTTP 409");
    expect(fetchMock).toHaveBeenCalledOnce();
  } finally {
    vi.unstubAllGlobals();
  }
});
