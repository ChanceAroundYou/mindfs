import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import { I18nProvider, translateNow } from "../src/i18n";
import { WorkspaceProjectRow, openWorkspaceProjectTarget } from "../src/components/workspace/WorkspaceProjectRow";
import type { WorkspaceProjectGroup } from "../src/shared/workspaceBoardTypes";

const longName = "A very long project name that should remain readable and point to the right node";
const group = (nodeId: string): WorkspaceProjectGroup => ({
  key: `${nodeId}::same-root`, rootId: "same-root", nodeId, rootName: longName, color: null, tasks: [],
});

describe("workspace project summary", () => {
  it("opens the exact node for same-name projects", () => {
    const onOpen = vi.fn();
    openWorkspaceProjectTarget(group("pc"), onOpen);
    openWorkspaceProjectTarget(group("fn"), onOpen);
    expect(onOpen.mock.calls).toEqual([["same-root", "pc"], ["same-root", "fn"]]);
  });

  it("wraps the full project name next to a node-colored multi-select toggle", () => {
    const html = renderToStaticMarkup(React.createElement(I18nProvider, null,
      React.createElement(WorkspaceProjectRow, { group: group("node"), selected: true, sessionCount: 2, onSelect: () => {}, onSelectOnly: () => {}, onOpen: () => {} }),
    ));
    expect(html).toContain('data-testid="workspace-project-summary"');
    expect(html).toContain(translateNow("task.workspaceProjectTaskSummary", { count: 0, sessions: 2 }));
    expect(html).toContain(longName);
    expect(html).not.toContain('type="checkbox"');
    expect(html).toContain('aria-pressed="true"');
    expect(html).toContain("overflow-wrap:anywhere");
    expect(html).not.toContain("text-overflow:ellipsis");
  });
});
