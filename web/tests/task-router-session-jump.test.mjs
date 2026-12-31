import assert from "node:assert/strict";
import { test } from "vitest";
import fs from "./source-map-fs.mjs";
import path from "node:path";

// Router 控制面会话不再占用普通 Task 的详情按钮；普通执行会话仍由执行者与运行详情进入。

test("task router session is retired from task detail while ordinary worker session access remains", () => {
  const root = path.resolve(import.meta.dirname, "..");
  const panel = fs.readFileSync(path.join(root, "src/components/task/TaskDetailPanel.tsx"), "utf8");
  const service = fs.readFileSync(path.join(root, "src/services/task/routerDecisions.ts"), "utf8");

  assert.doesNotMatch(service, /fetchRouterSession|router-session/, "retired session lookup is not exposed");
  assert.doesNotMatch(panel, /task-router-session|useTaskRouterSession|routerSession/, "task header no longer queries or exposes the hidden Router session");
  const highlights = fs.readFileSync(path.join(root, "src/components/task/TaskHighlights.tsx"), "utf8");
  assert.match(highlights, /onOpenSession\(executor\.sessionKey\)/, "ordinary worker sessions remain directly accessible");
  const runEntry = fs.readFileSync(path.join(root, "src/components/task/RunViewEntry.tsx"), "utf8");
  assert.match(runEntry, /onOpenSession/, "run details retain the ordinary execution session entry");

  // 状态不在任务顶部控制栏展示：状态数据仍然存在，看板卡片与执行详情继续用它。
  assert.doesNotMatch(panel, /data-testid="task-detail-status"/, "panel header must not render the status pill");
  assert.doesNotMatch(panel, /taskStatusLabel/, "panel header must not import/render the status label");
  const cardRows = fs.readFileSync(path.join(root, "src/components/task/TaskCardRows.tsx"), "utf8");
  assert.match(cardRows, /taskStatusLabel\(task\.status \|\| "", t\)/, "kanban card still labels the task status");
  assert.match(runEntry, /taskStatusLabel\(status, t\)/, "run detail still labels the turn status");

  // 过滤仍在服务端查询层；前端不新增会话列表可见性 hack。
  const sessionApi = fs.readFileSync(path.join(root, "src/services/session/sessionApi.ts"), "utf8");
  assert.doesNotMatch(sessionApi, /router-session/, "session service must not add client-side router visibility hacks");
});
