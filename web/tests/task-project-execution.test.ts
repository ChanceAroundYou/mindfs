import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import { RunViewEntry } from "../src/components/task/RunViewEntry";
import { ConversationMessages } from "../src/components/task/ConversationView";
import { RunNodeRunRow } from "../src/components/task/RunNodeRunRow";

const state = vi.hoisted(() => ({ engine: "conversation", error: "" }));
vi.mock("../src/i18n/index", () => ({ useI18n: () => ({ t: (key: string) => key, locale: "zh-CN" }) }));
vi.mock("../src/components/task/useRunViewEntry", () => ({
  useRunViewEntry: () => ({ runId: "", engineReady: true, engine: state.engine, runs: null, loading: false, error: state.error }),
  confirmSessionChange: () => false,
}));

const task = { id: "t", root_id: "r", status: "pending", task_template_id: "", task_template_name: "", created_at: "", updated_at: "" } as const;
const renderRun = (overrides: Record<string, unknown> = {}) => renderToStaticMarkup(createElement(RunViewEntry, {
  rootId: "r", taskId: "t", open: true, projectManaged: true, task: { ...task, ...overrides } as any,
}));

describe("project task execution evidence", () => {
  it("distinguishes approval, unstarted, in-flight and unknown", () => {
    state.engine = "conversation"; state.error = "";
    expect(renderRun()).toContain("task.projectRun.notStarted");
    expect(renderRun({ pending_approval: { kind: "gate" }, pending_reason: "await operator" })).toContain("task.projectRun.approval");
    expect(renderRun({ status: "running" })).toContain("task.projectRun.inflight");
    expect(renderRun({ started_at: "2026-12-27T00:00:00Z" })).toContain("task.projectRun.unknown");
    state.engine = "workflow";
    expect(renderRun()).toContain("task.projectRun.unknown");
    state.engine = "unavailable";
    expect(renderRun()).toContain("task.projectRun.unknown");
    expect(renderRun({ pending_approval: { kind: "gate" } })).toContain("task.projectRun.approval");
    expect(renderRun()).not.toContain("direct-node");
  });

  it("explains the separate project conversation", () => {
    const html = renderToStaticMarkup(createElement(ConversationMessages, { task: task as any, turns: [], locale: "zh-CN", projectManaged: true }));
    expect(html).toContain("task.projectRun.emptyConversation");
    expect(html).not.toContain("task.conversation.empty");
  });

  it("shows the actual node executor", () => {
    const html = renderToStaticMarkup(createElement(RunNodeRunRow, {
      nodeRun: { id: "nr", runflow_id: "r", graph_node_id: "research", status: "running", agent: "codex", model: "model-a" },
      displayName: "Research", isGate: false, deciding: false,
    } as any));
    expect(html).toContain("Research");
    expect(html).toContain("codex");
    expect(html).toContain("model-a");
  });
});
