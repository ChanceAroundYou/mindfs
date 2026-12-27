import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { TaskProjectPilot } from "../src/components/task/TaskProjectPilot";
import { describe, expect, it, vi } from "vitest";
import {
  fetchTaskProjectPilot,
  getProjectPilotActions,
  submitTaskProjectPilot,
  type TaskProjectPilotPreflight,
} from "../src/services/task/projectPilot";

vi.mock("../src/i18n/index", () => ({ useI18n: () => ({ t: (key: string) => key }) }));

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

describe("node-scoped task project pilot", () => {
  it("renders initialization or recovery without exposing cutover controls", () => {
    const render = (snapshot: TaskProjectPilotPreflight) => renderToStaticMarkup(createElement(TaskProjectPilot, {
      snapshot, actions: getProjectPilotActions(snapshot), busy: false, submitted: false,
      error: "", retry: async () => {}, run: async () => {},
    }));
    const cold = { ...ready, binding_state: "none", generation: 0, main_same_generation: false, can_initialize: true };
    expect(render(cold)).toContain("task.pilotAction.initialize");
    expect(render(cold)).not.toContain("task.pilotAction.switch");
    const lost = render({ ...cold, controls_enabled: false, binding_state: "lost", pilot_unavailable: true });
    expect(lost).toContain("task.pilotLost");
    expect(lost).toContain("task.pilotRefresh");
    expect(lost).not.toContain("task.pilotAction.initialize");
  });

  it("allows only explicit initialization on an unbound legacy task", () => {
    const cold = { ...ready, binding_state: "none", generation: 0, main_same_generation: false, can_initialize: true, read_mandate_generation: 0, adapter_ready: false };
    expect(getProjectPilotActions(cold)).toEqual(["initialize"]);
    for (const change of [{ binding_state: "lost" }, { owner: "project" }, { generation: 1 }, { can_initialize: false }, { frozen: true }, { controls_enabled: false }]) {
      expect(getProjectPilotActions({ ...cold, ...change })).toEqual([]);
    }
  });

  it("requires server controls, a binding token and verified generations", () => {
    expect(getProjectPilotActions({ ...ready, controls_enabled: false })).toEqual([]);
    expect(getProjectPilotActions({ ...ready, binding_token: undefined })).toEqual([]);
    expect(getProjectPilotActions({ ...ready, read_mandate_generation: undefined })).toEqual([]);
    expect(getProjectPilotActions(ready)).toEqual(["issue_read"]);
  });

  it("gates changes by readiness, owner, freeze and unresolved claims", () => {
    const frozen = { ...ready, phase: "frozen", frozen: true, read_mandate_active: true };
    expect(getProjectPilotActions(frozen)).toEqual(["switch", "rollback"]);
    expect(getProjectPilotActions({ ...frozen, unresolved_claims: 1 })).toEqual([]);
    expect(getProjectPilotActions({ ...frozen, adapter_ready: false })).toEqual(["rollback"]);
    const project = { ...ready, owner: "project", read_mandate_active: true };
    expect(getProjectPilotActions(project)).toEqual(["freeze", "register"]);
    expect(getProjectPilotActions({ ...project, pilot_registered: true })).toEqual(["revoke", "freeze"]);
  });

  it("offers explicit renewal for an expired registration", () => {
    const expired = { ...ready, owner: "project", pilot_registered: true, pilot_expired: true, pilot_renewable: true, read_mandate_active: true };
    expect(getProjectPilotActions(expired)).toContain("register");
    expect(getProjectPilotActions({ ...expired, pilot_renewable: false })).not.toContain("register");
    expect(getProjectPilotActions(expired)).not.toContain("propose");
    expect(getProjectPilotActions({ ...expired, unresolved_claims: 1 })).toContain("register");
    expect(getProjectPilotActions({ ...expired, pilot_registered: false, pilot_renewable: false, unresolved_claims: 1 })).not.toContain("register");
    const html = renderToStaticMarkup(createElement(TaskProjectPilot, {
      snapshot: { ...expired, pilot_expires_at: "2026-12-27T12:00:00Z" }, actions: getProjectPilotActions(expired),
      busy: false, submitted: false, error: "", retry: async () => {}, run: async () => {},
    }));
    expect(html).toContain("task.pilotExpiredRenewable");
    expect(html).toContain("2026-12-27T12:00:00Z");
  });

  it("offers only renewal even when an older server advertises revocation", () => {
    const stale = { ...ready, read_mandate_revocable: true, read_mandate_active: false };
    expect(getProjectPilotActions(stale)).toEqual(["issue_read"]);
  });

  it("offers proposal only with an eligible registration and active read delegation", () => {
    const pilot = { ...ready, owner: "project", pilot_registered: true, can_propose: true, eligible: true, read_mandate_active: true };
    expect(getProjectPilotActions(pilot)).toContain("propose");
    for (const change of [{ eligible: false }, { read_mandate_active: false }, { frozen: true }, { pilot_registered: false }]) {
      expect(getProjectPilotActions({ ...pilot, ...change })).not.toContain("propose");
    }
  });

  it("sends only a confirmed proposal with the current snapshot", async () => {
    const pilot = { ...ready, owner: "project", pilot_registered: true, can_propose: true, eligible: true, read_mandate_active: true };
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetchMock);
    try {
      await expect(submitTaskProjectPilot(target, pilot, "propose", " ")).rejects.toThrow();
      await submitTaskProjectPilot(target, pilot, "propose", " verify the example ");
      expect(fetchMock).toHaveBeenCalledOnce();
      expect(JSON.parse(fetchMock.mock.calls[0][1].body)).toEqual({
        action: "propose", instruction: "verify the example", generation: 2,
        read_mandate_generation: 4, binding_token: "binding-token",
      });
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("posts scoped snapshot values once and rejects unknown nodes", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetchMock);
    try {
      await submitTaskProjectPilot(target, { ...ready, read_mandate_active: true }, "freeze");
      expect(fetchMock).toHaveBeenCalledOnce();
      const [url, request] = fetchMock.mock.calls[0];
      expect(url).toMatch(/\/api\/tasks\/task%2F1\/project-pilot\?root_id=root\+%261$/);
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
