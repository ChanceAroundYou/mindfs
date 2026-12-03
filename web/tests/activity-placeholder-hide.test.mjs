import assert from "node:assert/strict";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider } from "../src/i18n/index.tsx";
import { ActivityMessage } from "../src/components/task/ActivityMessage.tsx";

// 空回复不再由前端补「正在回复…」占位：进行中的空 agent 行整条不渲染，
// 正文到达（Router 开场白或节点回复）后同一行直接填上。
const base = {
  id: "a1",
  task_id: "task-1",
  type: "agent_reply",
  author: "agent",
  role: "agent",
  body: "",
  workflow_choice: "empty",
  created_at: "2026-11-12T08:00:00Z",
};

const render = (node) => renderToString(React.createElement(I18nProvider, null, node));

test("ActivityMessage hides in-flight placeholder rows instead of inventing a status", () => {
  for (const status of ["pending", "running"]) {
    const html = render(
      React.createElement(ActivityMessage, { activity: { ...base, status } }),
    );
    assert.equal(html.trim(), "", `${status} 空回复不应渲染任何占位`);
  }

  const filled = render(
    React.createElement(ActivityMessage, {
      activity: { ...base, status: "running", body: "步骤 1/3: 分析" },
    }),
  );
  assert.match(filled, /步骤 1\/3: 分析/);
  assert.match(filled, /data-testid="activity-agent"/);
});

test("terminal empty replies keep the footer but do not invent a status", () => {
  const html = render(
    React.createElement(ActivityMessage, { activity: { ...base, status: "completed" } }),
  );
  assert.match(html, /data-testid="activity-footer"/);
  assert.doesNotMatch(html, /正在回复|等待回复|Replying|Waiting for a reply/);
});