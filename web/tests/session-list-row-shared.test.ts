import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import { SessionListRow } from "../src/components/session/SessionListRow";

const capture = vi.hoisted(() => vi.fn());
vi.mock("../src/components/session/SessionCard", () => ({ SessionCardMemo: (props: any) => { capture(props); return null; } }));
vi.mock("../src/i18n", () => ({ useI18n: () => ({ t: (key: string) => key }) }));

const source = { key: "s", session_key: "s" };
const base = { row: { type: "session" as const, session: source }, sessionByKey: new Map(), unreadKeys: new Set<string>(), selectedKey: "s", loadingChild: false, onToggleTask: vi.fn(), onLoadChild: vi.fn(), onCycleChild: vi.fn() };
const render = (props: React.ComponentProps<typeof SessionListRow>) => renderToStaticMarkup(React.createElement(SessionListRow, props));

describe("shared session row", () => {
  it("retains search highlighting and selection for single project", () => {
    render({ ...base, highlightQuery: "query" });
    expect(capture.mock.lastCall?.[0]).toMatchObject({ session: source, selected: true, highlightQuery: "query" });
  });
  it("scopes multi-project selection by node and supplies the project root", () => {
    const project = { rootId: "root", nodeId: "node-a", nodeColor: "red", headerColor: "red", selectedRootId: "root", selectedNodeId: "node-b" };
    render({ ...base, project });
    expect(capture.mock.lastCall?.[0]).toMatchObject({ session: { ...source, root_id: "root" }, selected: false, nodeColor: "red" });
    render({ ...base, project: { ...project, selectedNodeId: "node-a" } });
    expect(capture.mock.lastCall?.[0].selected).toBe(true);
  });
});
