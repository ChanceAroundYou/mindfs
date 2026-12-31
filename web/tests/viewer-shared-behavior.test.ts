import { describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { normalizeRelatedSessions } from "../src/shared/relatedSessions";
import { useResponsive as appResponsive } from "../src/app/appMisc";
import { useResponsive, isMobileWidth } from "../src/hooks/useResponsive";
import { Breadcrumbs } from "../src/components/file/Breadcrumbs";
import { fullFilePath } from "../src/components/file/fullFilePath";

vi.mock("../src/layout/ProjectChatBadge", () => ({ ProjectChatBadge: ({ rootDisplayName }: any) => createElement("button", { "data-project-chat": true }, rootDisplayName) }));
vi.mock("../src/i18n/index", () => ({ useI18n: () => ({ t: (key: string) => key }) }));

describe("shared viewer behavior", () => {
  it("normalizes aliases, drops invalid entries, keeps newest duplicate, and orders by recency", () => {
    expect(normalizeRelatedSessions([null, {}, { sourceSession: "a", created_at: "2024-01-01" },
      { session_key: "b", updated_at: "2024-03-01" }, { source_session: "a", session_name: "new", updated_at: "2024-02-01" }]))
      .toEqual([expect.objectContaining({ source_session: "b" }), expect.objectContaining({ source_session: "a", session_name: "new" })]);
    expect(normalizeRelatedSessions({ session_key: "single" })).toEqual([expect.objectContaining({ source_session: "single" })]);
  });
  it("retains partial metadata from equal-time and older records", () => {
    expect(normalizeRelatedSessions([{ source_session: "a", agent: "codex" },
      { sourceSession: "a", session_name: "name" }, { session_key: "a", updated_at: "2026-01-01" }]))
      .toEqual([expect.objectContaining({ agent: "codex", session_name: "name", updated_at: "2026-01-01" })]);
  });
  it("uses desktop semantics at 768", () => {
    expect(appResponsive).toBe(useResponsive);
    expect([767, 768, 769].map(isMobileWidth)).toEqual([true, false, false]);
  });
  it("uses the project chat link for file and directory roots without changing diff breadcrumbs", () => {
    const render = (kind: "directory" | "file" | "diff") => renderToStaticMarkup(createElement(Breadcrumbs, { kind, root: "/project", path: "dir/file" }));
    const directory = render("directory"), file = render("file"), diff = render("diff");
    expect(directory).toContain('data-project-chat="true"');
    expect(file).toContain('data-project-chat="true"');
    expect(diff).not.toContain('data-project-chat="true"');
    expect(directory).toMatch(/cursor:pointer[^>]*>file/);
    expect(file).toMatch(/cursor:default[^>]*>file/);
    expect(diff).toMatch(/cursor:default[^>]*>file/);
  });
  it("routes directory and file path segments without treating the project chat link as a path", () => {
    for (const kind of ["directory", "file", "diff"] as const) {
      const click = vi.fn();
      const tree = Breadcrumbs({ kind, root: "/project", path: "dir/file", onPathClick: click }) as any;
      const nodes: any[] = [];
      const walk = (value: any): void => {
        if (Array.isArray(value)) return value.forEach(walk);
        if (!value || typeof value !== "object" || !value.props) return;
        nodes.push(value);
        walk(value.props.children);
      };
      walk(tree);
      for (const label of ["dir", "file"]) {
        nodes.find(node => node.props.children === label && node.props.onClick)?.props.onClick();
      }
      expect(click.mock.calls.map(call => call[0])).toEqual(kind === "directory" ? ["dir", "dir/file"] : ["dir"]);
    }
  });

  it("joins the project root and file path using the root platform separator", () => {
    expect(fullFilePath("/srv/projects/mindfs/", "docs/README.md")).toBe("/srv/projects/mindfs/docs/README.md");
    expect(fullFilePath("C:\\work\\mindfs\\", "docs/README.md")).toBe("C:\\work\\mindfs\\docs\\README.md");
    expect(fullFilePath("/srv/mindfs", "/tmp/absolute.txt")).toBe("/tmp/absolute.txt");
  });

});
