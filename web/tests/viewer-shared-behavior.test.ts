import { describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { normalizeRelatedSessions } from "../src/shared/relatedSessions";
import { useResponsive as appResponsive } from "../src/app/appMisc";
import { useResponsive, isMobileWidth } from "../src/hooks/useResponsive";
import { Breadcrumbs } from "../src/components/file/Breadcrumbs";

vi.mock("../src/layout/ProjectNavigation", () => ({ ProjectPicker: ({ children }: any) => createElement("div", { "data-picker": true }, children) }));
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
  it("preserves project pickers and directory versus file and diff leaf behavior", () => {
    const render = (kind: "directory" | "file" | "diff") => renderToStaticMarkup(createElement(Breadcrumbs, { kind, root: "/project", path: "dir/file" }));
    const directory = render("directory"), file = render("file"), diff = render("diff");
    expect(directory).toContain('data-picker="true"');
    expect(file).toContain('data-picker="true"');
    expect(diff).not.toContain('data-picker="true"');
    expect(directory).toMatch(/cursor:pointer[^>]*>file/);
    expect(file).toMatch(/cursor:default[^>]*>file/);
    expect(diff).toMatch(/cursor:default[^>]*>file/);
  });
  it("routes root, directory, and leaf clicks according to view kind", () => {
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
      for (const label of ["/project", "dir", "file"]) {
        nodes.find(node => node.props.children === label && node.props.onClick)?.props.onClick();
      }
      expect(click.mock.calls.map(call => call[0])).toEqual(kind === "directory" ? [".", "dir", "dir/file"] : [".", "dir"]);
    }
  });

});
