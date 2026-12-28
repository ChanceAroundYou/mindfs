import { ManagedTaskList } from "../src/components/task/ManagedTaskList";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import { RecoveryActions } from "../src/components/task/ProjectTaskRecovery";
import { I18nProvider } from "../src/i18n";

function render(state: string, task = "task-demo", runId = "run-demo", action = "pact-demo", reviewAbsent = false) {
  const snapshot = {
    root_id: "root", task_id: "task-demo", binding_state: "bound", owner: "project", phase: "active",
    frozen: false, generation: 2, unresolved_claims: 0, main_same_generation: true, controls_enabled: true,
    binding_token: "private-token", adapter_ready: true, pilot_registered: true, eligible: true,
    recovery: { state, task_id: task, run_id: "run-demo", action_id: action, review_absent: reviewAbsent },
  };
  return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(RecoveryActions, {
    snapshot, runId, busy: false, error: "", run: vi.fn(), retry: vi.fn(), actions: [],
  }) }));
}

describe("project acceptance recovery", () => {
  it.each([
    ["owner_block", /保留阻塞|on hold/i], ["owner_repair", /返修|repair/i],
    ["owner_supplement", /补证|additional evidence/i],
    ["review_running", /等待|wait/i], ["review_timeout", /超时|timed out/i],
    ["review_not_requested", /未复核|not requested/i],
    ["review_invalid_output", /格式|format/i], ["review_not_passed", /未通过|did not pass/i],
    ["review_failed", /失败|failed/i], ["review_unknown", /未知|unknown/i],
    ["review_stale", /过期|stale/i], ["scope_conflict", /冲突|conflict/i],
    ["evidence_missing", /证据|evidence/i], ["auto_register", /自动|automatically/i],
    ["ready", /复用|reuse/i], ["approval_pending", /审批|approval/i],
    ["action_running", /等待|wait/i], ["completion_unknown", /未知|unknown/i],
    ["completion_applied", /生效|took effect/i], ["completed", /已完成|completed/i],
    ["archived", /归档|archived/i],
  ] as const)("explains %s with a read-only refresh", (state, reason) => {
    const html = render(state);
    expect(html).toMatch(reason);
    expect(html).toContain("run-demo");
    expect(html).toMatch(/刷新|refresh/i);
    expect(html).not.toContain("private-token");
    expect(html.match(/<button/g)).toHaveLength(1);
    if (["review_timeout", "review_invalid_output", "review_failed"].includes(state)) {
      expect(html).toContain("owner_evidence");
      expect(html).toContain("project_review");
      expect(html).toContain("processed");
      expect(html).toContain("Worker");
    }
    if (state === "review_unknown") expect(html).toContain("project_review");
    expect(html).not.toContain("retry_of");
    if (state.startsWith("completion_")) expect(html).toContain("pact-demo");
  });

  it.each(["ready", "auto_register", "review_stale"])("shows %s without inventing a review receipt", state => {
    const html = render(state, "task-demo", "run-demo", "", true);
    expect(html).toContain("run-demo");
    expect(html).not.toMatch(/复核通过|review passed|action_id=/i);
    expect(render(state, "task-demo", "run-demo", "")).not.toContain("run-demo");
  });

  it("rejects a recovery for a different task or unknown state", () => {
    expect(render("ready", "another")).not.toContain("run-demo");
    expect(render("review_timeout", "task-demo", "another")).not.toContain("pact-demo");
    expect(render("review_timeout", "task-demo", "run-demo", "")).not.toContain("project_review");
    expect(render("future")).not.toContain("pact-demo");
  });
});

it("shows only the matching Run's status next to pending and links to recovery without an access warning", () => {
  const list = (run_id: string) => renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(ManagedTaskList, {
      root: "root", node: "node", onRecovery: vi.fn(),
      tasks: [{ id: "a", root_id: "root", status: "pending", name: "Demo", runflow_id: "current",
        task_template_id: "", task_template_name: "", created_at: "", updated_at: "" }],
      pilots: [{ task_id: "a", eligible: true, expires_at: "", review: { run_id, state: "review_timeout" } }],
    }),
  }));
  expect(list("current")).toMatch(/复核超时|Review timed out/);
  expect(list("current")).toContain('data-status="pending"');
  expect(list("current")).not.toContain("pr-managed-dot");
  expect(list("stale")).not.toMatch(/复核超时|Review timed out/);
});
