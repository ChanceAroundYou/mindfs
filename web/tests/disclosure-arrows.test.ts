import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, test } from "vitest";
import { I18nProvider } from "../src/i18n/index";
import { TaskInspectEntries } from "../src/components/task/TaskInspectEntries";
import { AgentSelectorTrigger } from "../src/components/agent/AgentSelectorTrigger";
import { ChildTreeChevronIcon } from "../src/components/session/sessionListShared";
import { TaskGroupChevronIcon } from "../src/components/task/taskIcons";

test("task capsules put the arrow after the label", () => {
  const html = renderToStaticMarkup(React.createElement(I18nProvider, null,
    React.createElement(TaskInspectEntries, {rootId:"r",taskId:"t",onOpenSession:()=>{}})));
  const pills = html.match(/<button[^>]+aria-expanded="false".*?<\/button>/g) || [];
  expect(pills.length).toBeGreaterThanOrEqual(2);
  for (const pill of pills) expect(pill).toMatch(/<\/span>\s*<svg/);
});

test("agent trigger and group trees share the same closed and open directions", () => {
  for (const open of [false, true]) {
    const trigger = renderToStaticMarkup(React.createElement(AgentSelectorTrigger, {
      agent:"claude", modelLabel:"sonnet", open, compact:true, showChevron:true, onClick:()=>{},
    }));
    expect(trigger).toContain('aria-expanded="' + open + '"');
    expect(trigger).toMatch(/sonnet<\/span><svg/);
    for (const html of [trigger,
      renderToStaticMarkup(React.createElement(TaskGroupChevronIcon,{collapsed:!open})),
      renderToStaticMarkup(React.createElement(ChildTreeChevronIcon,{mode:open ? 1 : 0})),
    ]) expect(html).toContain(open ? "rotate(90deg)" : "rotate(0deg)");
  }
});
