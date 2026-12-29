import { beforeEach, expect, it, vi } from "vitest";
import { createTask } from "../src/services/task/crud";

const { request, report } = vi.hoisted(() => ({ request: vi.fn(), report: vi.fn() }));
vi.mock("../src/services/net/api", () => ({ protectedJSON: request }));
vi.mock("../src/services/net/error", () => ({ reportError: report }));
vi.mock("../src/services/net/base", () => ({ appURL: (url: string) => url }));
vi.mock("../src/services/net/rootNode", () => ({ getRootNodeId: () => "worker" }));
vi.mock("../src/services/task/projectWorkspace", () => ({ requireProjectNode: vi.fn() }));
vi.mock("../src/i18n", () => ({ translateNow: (key: string, data: object) => [key, data] }));

beforeEach(() => vi.clearAllMocks());

it("preserves a retained card and reports dispatch failure without retrying", async () => {
  const card = { task: { id: "t", task_number: 296 }, dispatch_error: "unavailable" };
  request.mockResolvedValueOnce(card);
  const body = 'inspect {"workflow":"embedded"}';
  expect(await createTask("r", body, false, "new", "", "worker", {
    workflowChoice: "specified", workflowVersionId: "ice:draft-r1", startImmediately: false,
  })).toBe(card);
  expect(request).toHaveBeenCalledTimes(1);
  expect(JSON.parse(request.mock.calls[0][1].body)).toMatchObject({
    root_id: "r", input: body, workflow_choice: "specified",
    workflow_version_id: "ice:draft-r1", start_immediately: false,
  });
  expect(report).toHaveBeenCalledWith("task.action_failed", ["task.dispatchFailed", { id: 296, reason: "unavailable" }]);
});

it("distinguishes pending project management from a failed launch", async () => {
  const card = { task: { id: "t", runflow_id: "run" }, project_handoff_pending: true };
  request.mockResolvedValueOnce(card);
  expect(await createTask("r", "start")).toBe(card);
  expect(report).toHaveBeenCalledWith("task.action_failed", ["task.managementPending", { id: "t" }], { severity: "warning" });
});

it("returns a dispatched task without a warning", async () => {
  request.mockResolvedValueOnce({ task: { id: "t", runflow_id: "run" } });
  await createTask("r", "start");
  expect(report).not.toHaveBeenCalled();
});
