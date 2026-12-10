// T4：归档卡片默认紧凑，但历史与详情完整保留。
//
// 归档卡默认只留标题 / 终态 / 完成时间 / 简短摘要；长提醒、收尾长文本与
// 过程正文一律收起。详情面板（TaskDetailPanel）仍渲染完整活动、收尾摘要、
// completion/verification 结构化证据与审批记录，不因归档被裁剪。

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider } from "../src/i18n/index.tsx";
import { TaskCardRows } from "../src/components/task/TaskCardRows.tsx";

const renderCard = (task) =>
  renderToString(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(TaskCardRows, {
        task: {
          id: "task-1",
          root_id: "root-1",
          task_template_id: "",
          task_template_name: "",
          status: "success",
          name: "登录接口",
          ...task,
        },
        sessionKeys: [],
        sessionByKey: {},
        getNodeColor: () => null,
        onOpenSession: () => {},
        onMove: () => {},
        onShowSessionError: () => {},
      }),
    ),
  );

const LONG_ATTENTION = "这是一条很长的过程提醒，本不该塞进归档卡片的默认视图。".repeat(8);

test("归档卡默认紧凑：长 attention 收起，保留标题/终态/完成时间/摘要", () => {
  const html = renderCard({
    archived_at: "2026-12-10T10:00:00Z",
    completed_at: "2026-12-10T09:30:00Z",
    result_summary: "接口完成，测试全绿",
    latest_attention: { body: LONG_ATTENTION, severity: "warning", created_at: "2026-12-10T09:00:00Z" },
  });
  assert.doesNotMatch(html, /data-testid="task-card-attention"/, "归档卡默认不展示 attention 段");
  assert.ok(!html.includes(LONG_ATTENTION.slice(0, 12)), "长提醒正文不得出现在默认视图");
  assert.match(html, /登录接口/, "标题保留");
  assert.match(html, /已完成|Completed/, "终态保留");
  assert.match(html, /data-testid="task-card-completed-at"/, "完成时间保留");
  assert.match(html, /接口完成，测试全绿/, "简短摘要保留");
});

test("完成摘要只出现一次：卡片不额外渲染 completion evidence 长文本", () => {
  const html = renderCard({
    archived_at: "2026-12-10T10:00:00Z",
    completed_at: "2026-12-10T09:30:00Z",
    result_summary: "接口完成，测试全绿",
  });
  const resultBlocks = html.match(/data-testid="task-card-result"/g) || [];
  assert.equal(resultBlocks.length, 1, "result_summary 只有一份摘要块");
  assert.doesNotMatch(html, /completion-evidence/, "卡片不自行渲染完成证据长文本");
});

test("未归档卡片仍展示 attention（紧凑规则不回归）", () => {
  const html = renderCard({
    latest_attention: { body: "需要你看一眼", severity: "warning", created_at: "2026-12-10T09:00:00Z" },
  });
  assert.match(html, /data-testid="task-card-attention"/);
  assert.match(html, /需要你看一眼/);
});

test("详情面板不因归档裁剪历史、结构化证据与审批记录", () => {
  const detail = readFileSync(new URL("../src/components/task/TaskDetailPanel.tsx", import.meta.url), "utf8");
  assert.match(detail, /<ConversationView/, "完整活动对话仍然渲染");
  assert.match(detail, /<TaskInspectEntries/, "completion/verification 结构化证据仍然渲染");
  assert.doesNotMatch(detail, /archived_at/, "详情不按归档状态裁剪内容");

  const conversation = readFileSync(new URL("../src/components/task/ConversationView.tsx", import.meta.url), "utf8");
  assert.doesNotMatch(conversation, /archived_at/, "归档不改变活动排序/隐藏语义");
});