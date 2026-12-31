import { expect, test } from "vitest";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { I18nProvider } from "../src/i18n";
import { editKeyAction, InlineEditor } from "../src/components/common/InlineEditor";
import { readFileSync } from "node:fs";

test("session rename controls use the session node color", () => {
  const html = renderToStaticMarkup(React.createElement(I18nProvider, null,
    React.createElement(InlineEditor, { value: "Name", label: "Rename", accentColor: "#cc8844", onChange: () => {}, onSave: () => {}, onCancel: () => {} })));
  expect(html).toContain("border-color:#cc8844");
  expect(html).toContain("color:#cc8844");
  const read = (path: string) => readFileSync(new URL(`../src/${path}`, import.meta.url), "utf8");
  expect(read("components/session/SessionCard.tsx")).toContain("accentColor={effectiveNodeColor || undefined}");
  expect(read("components/session/SessionViewerHeader.tsx")).toContain("accentColor={accent}");
  expect(read("app/useAppSessionView.tsx")).toContain('getDisplayNodeColor(String(selectedSession?.root_id || currentRootId || ""), headerMenuNodeId)');
});

test("editor separates IME, line breaks, explicit save and cancellation", () => {
  expect(editKeyAction({key:"Enter"})).toBe("save");
  expect(editKeyAction({key:"Escape"})).toBe("cancel");
  expect(editKeyAction({key:"Enter",isComposing:true})).toBeUndefined();
  expect(editKeyAction({key:"Escape",keyCode:229})).toBeUndefined();
  expect(editKeyAction({key:"Enter"}, true)).toBeUndefined();
  expect(editKeyAction({key:"Enter",metaKey:true}, true)).toBe("save");
  expect(editKeyAction({key:"Enter",ctrlKey:true}, true)).toBe("save");
});

test("preview sorting uses session activity without adding unrelated cached sessions", async () => {
  const { sessionChoices } = await import("../src/components/task/NodeSessionMenu");
  const result = sessionChoices([{key:"a",name:"A",time:"2026-01-01"}, {key:"b", name:"B"}], {
    b:{name:"Review",text:"answer",updated_at:"2026-01-02"},
    unrelated:{name:"Other",text:"private",updated_at:"2026-01-03"},
  });
  expect(result.map(item => item.name)).toEqual(["Review","A"]);
  expect(result[0].text).toBe("answer");
});

test("earlier task sessions remain available without any alternatives in the active round", async () => {
  const { taskSessionCandidates } = await import("../src/components/task/NodeSessionMenu");
  const earlier = { name: "Review", text: "ok", updated_at: "2026-12-01" };
  const data = { earlier, current: earlier };
  expect(taskSessionCandidates([], data, "current", "")).toEqual([{key:"earlier", name:"Review"}]);
  expect(taskSessionCandidates([{key:"earlier", name:"Review"}], data, "current", "")).toHaveLength(1);
});

test("node times use local calendar days and tail skips tool and reasoning blocks", async () => {
  const { sessionTime } = await import("../src/components/task/NodeSessionMenu");
  const { sessionTail } = await import("../src/services/task/runView");
  const now = new Date(2026, 0, 1, 10);
  expect(sessionTime(+now, "zh-CN", now)).toBe("10:00");
  expect(sessionTime(+new Date(2025, 11, 31), "zh-CN", now)).toBe("昨天");
  expect(sessionTime(+new Date(2025, 11, 30), "zh-CN", now)).toBe("12/30");
  expect(sessionTail({ exchanges: [{seq:1, role:"agent"}, {seq:2, role:"tool", content:"tool"}],
    blocks: {"1":[{seq:1,pos:0,type:"reasoning",text:"hidden"},{seq:1,pos:1,type:"text",text:"result"}]} } as any)).toBe("result");
});
