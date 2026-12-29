import { describe, expect, it } from "vitest";
import {
  normalizeWorkspaceRecentVisits,
  recordWorkspaceVisit,
  type WorkspaceRecentVisit,
} from "../src/shared/workspaceBoardTypes";
import {
  resolveWorkspaceRecentSessions,
  resolveWorkspaceSessionSummaries,
} from "../src/app/useAppWorkspaceBoardComposition";
import { isWorkspaceTaskVisible } from "../src/app/useWorkspaceBoard";
import type { KanbanTask } from "../src/shared/taskTypes";
import type { MultiProjectSessionGroup } from "../src/app/appSession";

const visit = (rootId: string, nodeId: string, sessionKey: string, visitedAt: string): WorkspaceRecentVisit => ({ rootId, nodeId, sessionKey, visitedAt });

function group(nodeId: string, rootName: string, sessions: MultiProjectSessionGroup["sessions"]): MultiProjectSessionGroup {
  return { rootId: "same-root", rootName, latestSessionTime: "", sessions, totalCount: sessions.length, _nodeId: nodeId };
}

describe("workspace dashboard model", () => {
  it("counts only visible pending and running work once per task", () => {
    const tasks = [
      { id: "pending", status: "pending" },
      { id: "started", status: "pending", started_at: "2026-12-29" },
      { id: "live", status: "running" },
      { id: "live-awaiting", status: "running", pending_asks: [{id:"ask"}] },
      { id: "done", status: "success" },
      { id: "archived", status: "running", archived_at: "2026-12-29" },
      { id: "cancelled", status: "cancelled" },
      { id: "failure", status: "cancelled", last_error: "failed" },
    ] as KanbanTask[];
    expect(tasks.filter(isWorkspaceTaskVisible).map(task => task.id)).toEqual(["started", "live", "live-awaiting", "failure"]);
  });

  it("records recency by node, project, and session, with newest visits first", () => {
    const old = visit("same-root", "pc", "session-a", "2026-01-01T00:00:00Z");
    const otherNode = visit("same-root", "fn", "session-a", "2026-01-02T00:00:00Z");
    const moved = recordWorkspaceVisit([old, otherNode], visit("same-root", "pc", "session-a", "2026-01-03T00:00:00Z"));
    expect(moved).toEqual([
      visit("same-root", "pc", "session-a", "2026-01-03T00:00:00Z"),
      otherNode,
    ]);
  });

  it("normalizes stored recents, deduplicates them, and caps corrupt or oversized input", () => {
    const recent = normalizeWorkspaceRecentVisits([
      visit("p", "n", "s", "2026-01-01T00:00:00Z"),
      visit("p", "n", "s", "2026-02-03T00:00:00Z"),
      ...Array.from({ length: 20 }, (_, index) => visit("p", "n", `s${index}`, `2026-01-0${index % 9 + 1}T00:00:00Z`)),
      { rootId: "p", nodeId: "n", sessionKey: "bad", visitedAt: "" },
    ]);
    expect(recent).toHaveLength(12);
    expect(recent[0]).toEqual(visit("p", "n", "s", "2026-02-03T00:00:00Z"));
  });

  it("resolves recent sessions and ordinary pending sessions without crossing same-name nodes", () => {
    const groups = [
      group("pc", "docs · pc", [
        { key: "session-a", session_key: "session-a", name: "PC session", pending: true },
        { key: "task-session", task_id: "task-1", pending: true },
        { key: "child-session", parent_session_key: "session-a", awaiting_answer: true },
      ]),
      group("fn", "docs · fn", [
        { key: "session-a", session_key: "session-a", title: "FN session", agent: "codex", updated_at: "2026-01-03T00:00:00Z", awaiting_answer: true },
      ]),
    ] as MultiProjectSessionGroup[];

    const recent = resolveWorkspaceRecentSessions([visit("same-root", "fn", "session-a", "2026-01-04T00:00:00Z")], groups);
    expect(recent).toHaveLength(1);
    expect(recent[0]).toMatchObject({ nodeId: "fn", projectName: "docs · fn", sessionTitle: "FN session" });

    const summaries = resolveWorkspaceSessionSummaries(groups);
    expect(summaries[1].session).toMatchObject({ agent: "codex", updated_at: "2026-01-03T00:00:00Z" });
    expect(recent[0].session).toBe(summaries[1].session);
    expect(summaries.map(({ nodeId, sessionKey, state, projectName }) => ({ nodeId, sessionKey, state, projectName }))).toEqual([
      { nodeId: "pc", sessionKey: "session-a", state: "running", projectName: "docs · pc" },
      { nodeId: "fn", sessionKey: "session-a", state: "awaiting", projectName: "docs · fn" },
    ]);
  });
  it("uses disambiguated project labels for recent and active sessions", () => {
    const groups = [group("pc", "docs", [{ key: "s", session_key: "s", pending: true }]), group("fn", "docs", [{ key: "s", session_key: "s", pending: true }])] as MultiProjectSessionGroup[];
    const label = (_root: string, node: string) => `docs · ${node}`;
    expect(resolveWorkspaceRecentSessions([visit("same-root", "fn", "s", "2026-01-04T00:00:00Z")], groups, label)[0].projectName).toBe("docs · fn");
    expect(resolveWorkspaceSessionSummaries(groups, label).map(item => item.projectName)).toEqual(["docs · pc", "docs · fn"]);
  });

});
