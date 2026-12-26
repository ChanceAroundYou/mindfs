import { createElement as el } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, test } from "vitest";
import { I18nProvider } from "../src/i18n";
import { AskUserQuestionCard } from "../src/components/session/AskUserQuestionCard";

test("已答复卡片的选项沿用绿色，重放 running 时也保留答案", () => {
  const html = renderToStaticMarkup(el(I18nProvider, null, el(AskUserQuestionCard, {
    active: true, rootId: "r", sessionKey: "s",
    toolCall: { callId: "a", status: "running", kind: "ask_user", meta: {
      questions: [{ question: "选择", options: [{ label: "A" }, { label: "B" }] }],
      answers: { q_0: "A" },
    } },
  })));
  expect(html).toContain('data-state="answered"');
  const selected = html.match(/<label[^>]*><input[^>]*checked[^>]*>/)?.[0];
  expect(selected).toBeDefined();
  expect(selected).not.toContain("239, 68, 68");
  expect(selected).toContain("34, 197, 94");
});

test.each([false, true])("回答确认前选项控件保持红色（多选 %s）", (multiSelect) => {
  const html = renderToStaticMarkup(el(I18nProvider, null, el(AskUserQuestionCard, {
    active: true, rootId: "r", sessionKey: "s",
    toolCall: { callId: "a", status: "running", kind: "ask_user", meta: {
      questions: [{ question: "选择", multiSelect, options: [{ label: "A" }, { label: "B" }] }],
    } },
  })));
  expect(html).toContain('data-state="waiting"');
  expect(html.match(/<input[^>]*>/)?.[0]).toContain("accent-color:#ef4444");
  expect(html).not.toContain("#16a34a");
});
