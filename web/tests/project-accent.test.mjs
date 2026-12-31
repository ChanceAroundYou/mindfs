import { createElement as h } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, test } from "vitest";
import { I18nProvider } from "../src/i18n";
import { ProjectNavigation, useProjectAccent } from "../src/layout/ProjectNavigation";
import { MobileNavigation } from "../src/components/shell/MobileNavigation";
import { projectAccentStyle } from "../src/shared/styles";

const projects = [
  { node: "other", root: "demo", color: "#7c6bd6" },
  { node: "local", root: "demo", color: "#f59e0b" },
];
function Probe({ node }) {
  const color = useProjectAccent("demo", node, "#3b82f6");
  return h("span", { style: projectAccentStyle(color) }, color);
}
function render(child, node = "local") {
  return renderToStaticMarkup(h(I18nProvider, null,
    h(ProjectNavigation.Provider, { value: { projects, node } }, child)));
}

test("project accent follows the exact node and root and clears when absent", () => {
  expect(render(h(Probe))).toContain("--accent-color:#f59e0b");
  expect(render(h(Probe, { node: "other" }))).toContain("--accent-color:#7c6bd6");
  expect(render(h(Probe, { node: "missing" }))).toContain("--accent-color:#3b82f6");
  expect(projectAccentStyle("  ")).toEqual({});
  expect(projectAccentStyle("var(--accent-color)")).toEqual({});
});

test("each bottom tab uses the active project color for its label and icon with a transparent background", () => {
  for (const value of ["workspace", "board", "files", "chat"]) {
    for (const { node, color } of projects) {
      const html = render(h(MobileNavigation, { root: "demo", value, onChange() {} }), node);
      const active = html.match(/<button[^>]*aria-selected="true"[^>]*>.*?<\/button>/g);
      expect(active).toHaveLength(1);
      expect(active[0]).toContain("color:" + color);
      expect(active[0]).toContain("background:transparent");
      expect(active[0]).toContain("currentColor");
      expect(html.match(/aria-selected="false"/g)).toHaveLength(3);
    }
  }
});
