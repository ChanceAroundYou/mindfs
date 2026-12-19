import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "vitest";
import {
  TASK_ACTION_BUTTON_META,
  taskActionButtons,
  taskCardActions,
} from "../src/components/task/taskCardActions.ts";

// 看板任务卡与任务详情 header 「此刻真正可做的动作」只有一份定义
// （taskCardActions.ts）。
//
// 2026-12 新 Task 状态模型：pending / running / success / cancelled。
// pending 由 started_at 再拆成「未开始」（start+cancel）与「待处理」（complete+cancel）。
// 归档只改变 UI 分组，不改变终态；归档卡先取消归档，再由用户显式重开。

const startedAt = "2026-12-01T00:00:00Z";

const task = (extra = {}) => ({
  status: "pending",
  started_at: startedAt,
  create_worktree: false,
  ...extra,
});

const withWorktree = (extra = {}) => task({
  create_worktree: true,
  worktree_path: "/x/.worktree/t1",
  ...extra,
});

test("未开始：开始 + 取消（还没有产出可交付，所以没有「完成」）", () => {
  assert.deepEqual(taskCardActions(task({ started_at: "" })), ["start", "cancel"]);
  assert.deepEqual(taskCardActions(task({ started_at: undefined })), ["start", "cancel"]);
});

test("待处理：完成 + 取消", () => {
  assert.deepEqual(taskCardActions(task()), ["complete", "cancel"]);
});

test("运行中：只有终止（它会真停会话与工作流，落回待处理）", () => {
  assert.deepEqual(taskCardActions(task({ status: "running" })), ["terminate"]);
});

test("有活着的 worktree 时，未结束的任务先给「收尾」", () => {
  assert.deepEqual(taskCardActions(withWorktree()), ["finish-worktree", "complete", "cancel"]);
  // 运行中不摆收尾：树是这一轮正在写的工作区，唯一动作是终止。
  assert.deepEqual(taskCardActions(withWorktree({ status: "running" })), ["terminate"]);
});

test("终态：重新打开 + 归档；worktree 还在就再给收尾", () => {
  for (const status of ["success", "cancelled"]) {
    assert.deepEqual(taskCardActions(task({ status })), ["reopen", "archive-task"], status);
    assert.deepEqual(
      taskCardActions(withWorktree({ status })),
      ["finish-worktree", "reopen", "archive-task"],
      `${status}: a live worktree is exactly what finish is for`,
    );
  }
});

test("Workflow 可重试任务在已启动且未归档时提供继续；归档后先取消归档", () => {
  assert.deepEqual(
    taskCardActions(task({ workflow_retryable: true, started_at: "" })),
    ["start", "cancel"],
    "未开始的 pending 还没有可恢复的执行",
  );
  assert.deepEqual(
    taskCardActions(task({ execution_engine: "workflow", workflow_retryable: true })),
    ["resume", "complete", "cancel"],
  );
  assert.deepEqual(
    taskCardActions(task({ status: "success", execution_engine: "workflow", workflow_retryable: true })),
    ["resume", "reopen", "archive-task"],
  );
  assert.deepEqual(
    taskCardActions(task({ status: "cancelled", workflow_retryable: true, archived_at: "2026-12-18T00:00:00Z" })),
    ["unarchive-task"],
    "归档卡不直接给继续/返回",
  );
});

test("已归档：只给取消归档（删除由 taskActionButtons 追加）", () => {
  assert.deepEqual(
    taskCardActions(task({ status: "success", archived_at: "2026-12-18T00:00:00Z" })),
    ["unarchive-task"],
  );
  assert.deepEqual(
    taskCardActions(withWorktree({ status: "success", archived_at: "2026-12-18T00:00:00Z" })),
    ["unarchive-task"],
    "归档语义是「这条已经翻篇」，不再摆收尾键",
  );
});

test("worktree 目录已删或从未建过：不给收尾", () => {
  assert.deepEqual(
    taskCardActions(withWorktree({ worktree_missing: true })),
    ["complete", "cancel"],
    "nothing left to tear down",
  );
  assert.deepEqual(
    taskCardActions(task({ worktree_path: "/x" })),
    ["complete", "cancel"],
    "create_worktree 才是「用不用 worktree」的开关",
  );
});

test("暂停不再作为任务动作出现", () => {
  const samples = [
    task(),
    task({ started_at: "" }),
    task({ status: "running" }),
    task({ status: "success" }),
    task({ status: "cancelled" }),
    task({ status: "success", archived_at: "2026-12-18T00:00:00Z" }),
  ];
  for (const sample of samples) {
    assert.ok(!taskCardActions(sample).includes("pause"), JSON.stringify(sample));
  }
});

test("删除不进共享动作表，只由 taskActionButtons 给终态追加在最右", () => {
  const samples = [
    task(),
    task({ started_at: "" }),
    task({ status: "running" }),
    withWorktree(),
    task({ status: "success" }),
    withWorktree({ status: "success" }),
    task({ status: "cancelled", archived_at: "2026-12-18T00:00:00Z" }),
  ];
  for (const sample of samples) {
    assert.ok(!taskCardActions(sample).includes("delete-task"), JSON.stringify(sample));
  }
  assert.deepEqual(taskActionButtons(task({ status: "running" })), ["terminate"]);
  assert.deepEqual(taskActionButtons(task({ started_at: "" })), ["start", "cancel"]);
  assert.deepEqual(taskActionButtons(task({ status: "success" })), ["reopen", "archive-task", "delete-task"]);
  assert.deepEqual(
    taskActionButtons(withWorktree({ status: "success" })),
    ["finish-worktree", "reopen", "archive-task", "delete-task"],
  );
  assert.deepEqual(
    taskActionButtons(task({ status: "success", archived_at: "2026-12-18T00:00:00Z" })),
    ["unarchive-task", "delete-task"],
  );
});

test("每个动作都有文案键与档位，且两种语言都写了", () => {
  const zh = readFileSync(new URL("../src/i18n/locales/zh-CN-tasks.ts", import.meta.url), "utf8");
  const en = readFileSync(new URL("../src/i18n/locales/en-US-tasks.ts", import.meta.url), "utf8");
  const keys = Object.keys(TASK_ACTION_BUTTON_META);
  assert.equal(keys.length, 11, "the shared table covers every button, delete included");
  for (const [action, meta] of Object.entries(TASK_ACTION_BUTTON_META)) {
    assert.match(meta.labelKey, /^task\./, `${action}: labels come from the task namespace`);
    assert.ok(["default", "primary", "success", "warn"].includes(meta.tone), `${action}: known tone`);
    assert.match(zh, new RegExp(`"${meta.labelKey}": `), `${action}: zh label missing`);
    assert.match(en, new RegExp(`"${meta.labelKey}": `), `${action}: en label missing`);
  }
});

test("卡片与详情 header 读同一份动作表、同一套图形与配色", () => {
  const card = readFileSync(new URL("../src/components/task/TaskCardRows.tsx", import.meta.url), "utf8");
  const panel = readFileSync(new URL("../src/components/task/TaskDetailPanel.tsx", import.meta.url), "utf8");
  for (const [name, source] of [["card", card], ["detail", panel]]) {
    assert.match(source, /taskActionButtons\(task\)/, `${name}: action keys come from the shared list`);
    assert.match(source, /TASK_ACTION_BUTTON_META\[key\]/, `${name}: labels/tones come from the shared table`);
    assert.match(source, /taskActionIcons\[key\]/, `${name}: icons come from the shared map`);
    assert.match(source, /taskActionIconStyle\(/, `${name}: tone → colours go through one mapping`);
    // 旧的互斥条件不许回来：两处都不许再自己算「能不能完成 / 能不能重开」。
    assert.doesNotMatch(source, /canCompleteTask|canReopenTask/, name);
  }
  // 详情侧不许再出现自己的一套动作表。
  assert.doesNotMatch(panel, /taskDetailActions|TASK_DETAIL_ACTION_META/);
});

console.log("task-card-actions.test.mjs: OK");
