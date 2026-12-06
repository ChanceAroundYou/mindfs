import assert from "node:assert/strict";
import { test } from "vitest";
import fs from "./source-map-fs.mjs";
import path from "node:path";

// 顶部控制栏提供「Router 会话」跳转：只做展示层入口，不改访问权限；
// Router 会话仍由服务端列表查询过滤（type <> 'router'），这里不改那个过滤。

test("task router session jump", () => {
  const root = path.resolve(import.meta.dirname, "..");
  const panel = fs.readFileSync(path.join(root, "src/components/task/TaskDetailPanel.tsx"), "utf8");
  const hook = fs.readFileSync(path.join(root, "src/components/task/useTaskRouterSession.ts"), "utf8");
  const service = fs.readFileSync(path.join(root, "src/services/task/routerDecisions.ts"), "utf8");

  assert.match(service, /export async function fetchRouterSession/, "router session fetcher must exist");
  assert.match(
    service,
    /appURL\(`\/api\/tasks\/\$\{encodeURIComponent\(taskId\)\}\/router-session`, params, nodeId\)/,
    "router session request must go through appURL so nodeId is respected (no silent active-node drift)",
  );

  assert.match(hook, /fetchRouterSession\(rootId, taskId, nodeId\)/, "hook loads router session per task/node");
  assert.match(hook, /setSession\(null\)/, "hook clears session on error (button becomes disabled, not a crash)");

  assert.match(panel, /data-testid="task-router-session"/, "panel exposes a router-session jump button");
  assert.match(
    panel,
    /disabled=\{!routerSession\.session\?\.key\}/,
    "button is disabled when router session is missing (展示层，不造假跳转)",
  );
  assert.match(panel, /onOpenSession\(key\)/, "jump opens the normal session view by key (与普通会话一模一样)");
  assert.match(panel, /routerSession\.session\?\.key/, "jump reads the router session key");
  assert.match(panel, /useTaskRouterSession\(/, "panel resolves router session key via hook");
  assert.match(
    panel,
    /import \{ SessionTypeIcon \} from "\.\.\/common\/SessionTypeIcon"/,
    "router jump uses the repo's shared session icon, not a hand-drawn SVG",
  );
  assert.match(
    panel,
    /<SessionTypeIcon type="task" agent=\{routerSession\.session\?\.agent \|\| ""\} \/>/,
    "button content is the session jump icon; the readable name stays on title/aria-label",
  );
  assert.doesNotMatch(
    panel,
    />\s*\{t\("task\.routerSession\.label"\)\}\s*<\/button>/,
    "button must not render the text label as its content",
  );

  // 状态不在任务顶部控制栏展示：状态数据仍然存在，看板卡片与执行详情继续用它。
  assert.doesNotMatch(panel, /data-testid="task-detail-status"/, "panel header must not render the status pill");
  assert.doesNotMatch(panel, /taskStatusLabel/, "panel header must not import/render the status label");
  const cardRows = fs.readFileSync(path.join(root, "src/components/task/TaskCardRows.tsx"), "utf8");
  const runEntry = fs.readFileSync(path.join(root, "src/components/task/RunViewEntry.tsx"), "utf8");
  assert.match(cardRows, /taskStatusLabel\(task\.status \|\| "", t\)/, "kanban card still labels the task status");
  assert.match(runEntry, /taskStatusLabel\(status, t\)/, "run detail still labels the turn status");

  // 过滤仍在服务端查询层；前端不新增会话列表可见性 hack。
  const sessionApi = fs.readFileSync(path.join(root, "src/services/session/sessionApi.ts"), "utf8");
  assert.doesNotMatch(sessionApi, /router-session/, "session service must not add client-side router visibility hacks");
});
