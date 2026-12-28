import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import { I18nProvider } from "../src/i18n";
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

  it("keeps long project names available while clipping them to the row", () => {
    const html = renderToStaticMarkup(React.createElement(I18nProvider, null,
      React.createElement(WorkspaceProjectRow, { group: group("node"), onOpen: () => {} }),
    ));
    expect(html).toContain('data-testid="workspace-project-summary"');
    expect(html).toContain(`title="${longName}"`);
    expect(html).toContain(longName);
    expect(html).toContain("text-overflow:ellipsis");
  });
});
