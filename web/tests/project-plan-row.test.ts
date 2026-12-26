import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, test, vi } from "vitest";
import { I18nProvider } from "../src/i18n";
import { ProjectPlanRow } from "../src/components/task/ProjectPlanRow";

vi.mock("../src/components/common/MarkdownViewer", () => ({
  MarkdownViewer: ({ content }: { content: string }) => React.createElement("div", null, content),
}));

function render(stage = "", goal = "", roadmap = "", total = 0) {
  return renderToStaticMarkup(React.createElement(I18nProvider, null, React.createElement(ProjectPlanRow, {
    plan: { stage, goal, roadmap }, root: "my-root", counts: { done: total ? 2 : 0, total },
  })));
}

test("keeps a collapsed project plan even before the first plan is written", () => {
  const html = render();
  expect(html).toContain("<summary");
  expect(html).not.toMatch(/<details[^>]* open|<progress|0 \/ 0/);
});

test("the summary shows the current stage and progress, with the full goal and roadmap below", () => {
  const html = render("Acceptance", "Ship", "Review and release", 5);
  const summary = html.slice(0, html.indexOf("</summary>"));
  const body = html.slice(html.indexOf("</summary>"));
  expect(summary).toContain("Acceptance");
  expect(summary).toContain('role="progressbar"');
  expect(summary).toContain('aria-valuenow="2"');
  expect(summary).toContain('aria-valuemax="5"');
  expect(summary).toContain("2 / 5");
  expect(body).toContain("Ship");
  expect(body).toContain("Review and release");
});

test("uses the goal without a stage and never pretends a missing plan is a completed milestone", () => {
  expect(render("", "Ship").split("</summary>")[0]).toContain("Ship");
  expect(render("", "", "", 5)).toContain('aria-valuemax="5"');
});

test("keeps stage and goal distinct and turns a plain sequence into disclosure steps", () => {
  const html = render("Current work", "Product goal", "Design → Review → Release", 5);
  const body = html.slice(html.indexOf("</summary>"));
  expect(body.indexOf("Current work")).toBeLessThan(body.indexOf("Product goal"));
  expect(body).toContain('class="pr-plan-roadmap"');
  expect(body).toContain("<ol");
  expect(body.match(/<li>/g)).toHaveLength(3);
  expect(body).not.toContain("→");
  expect(body).not.toContain("progressbar");
});

test("preserves Markdown and literal arrows and avoids repeating the same goal", () => {
  for (const roadmap of ["## Sequence\nA → B", "Check `a → b`", "a → → b", "[A → B](guide.md)", "a→b"]) {
    const html = render("Baseline", "Baseline", roadmap);
    const body = html.slice(html.indexOf("</summary>"));
    expect(body.match(/Baseline/g)).toHaveLength(1);
    expect(body).not.toContain("<ol");
    expect(body).toContain("→");
  }
});
