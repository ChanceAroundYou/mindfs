import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

const read = (path) => readFileSync(new URL(`../src/${path}`, import.meta.url), "utf8");

test("workspace overview separates attention, running, recents, and project summaries", () => {
  const app = read("app/useAppViewComposition.ts");
  const appTypes = read("app/useAppWorkspaceBoardComposition.ts");
  const panel = read("app/useAppKanbanTaskPanel.tsx");
  const view = read("components/task/TaskBoardView.tsx");
  const board = read("components/workspace/WorkspaceBoard.tsx");
  const taskRow = read("components/workspace/WorkspaceTaskRow.tsx");
  const projectRow = read("components/workspace/WorkspaceProjectRow.tsx");
  const quick = read("components/workspace/WorkspaceQuickLaunch.tsx");
  const storage = read("shared/workspaceBoardTypes.ts");
  const zh = read("i18n/locales/zh-CN-tasks.ts");
  const en = read("i18n/locales/en-US-tasks.ts");

  assert.match(app, /workspaceBoard,[\s\S]*?recentSessions, activeSessions, recordWorkspaceVisit, quickLaunchProjects/);
  assert.match(panel, /recentSessions=\{recentSessions\}/);
  assert.match(panel, /activeSessions=\{activeSessions\}/);
  assert.match(board, /FloatingScroll scrollKey="workspace"/);
  assert.match(board, /task\.workspaceAttention/);
  assert.match(board, /task\.workspaceRunning/);
  assert.match(board, /task\.workspaceRecentSessions/);
  assert.match(board, /task\.workspaceProjects/);
  assert.match(board, /isTaskRequiringAttention|isTaskAwaitingAttention/);
  assert.doesNotMatch(board + appTypes, /workspaceFilterAll|loadWorkspaceFilter|onFilterChange/);
  assert.doesNotMatch(board, /groupLabel|<h3/);
  assert.match(board, /onOpenSession\(session\.sessionKey, session\.rootId, recent \? session\.taskId : "", session\.nodeId\)/);
  assert.match(board, /onOpenTask/);
  assert.match(view, /onMove=\{handleMoveKanbanTask\}/);
  assert.match(taskRow, /onMove=\{onMove\}/);
  assert.match(projectRow, /onClick=\{\(\) => openWorkspaceProjectTarget\(group, onOpen\)\}/);
  assert.match(projectRow, /onOpen\(group\.rootId, group\.nodeId\)/);
  assert.match(quick, /onClick=\{\(\) => onPick\(group\.rootId, group\.nodeId\)\}/);
  assert.match(board, /<WorkspaceQuickLaunch projects=\{selection === null \? quickLaunchProjects : chosen\}/);
  assert.match(board, /title=\{t\("common\.refresh"\)\}/);
  assert.match(storage, /WORKSPACE_RECENT_VISITS_STORAGE_KEY/);
  assert.match(appTypes, /groupsWithPresence/);
  assert.match(view, /onRecordWorkspaceVisit\(rootId, nodeId, sessionKey\)/);
  assert.match(view, /handleTaskSessionDrawerOpen\(sessionKey, rootId, taskId, nodeId\)/);

  const keys = [
    "task.workspaceAttention", "task.workspaceRunning", "task.workspaceRecentSessions", "task.workspaceProjects",
    "task.workspaceNoAttention", "task.workspaceNoRunning", "task.workspaceNoRecentSessions",
    "task.workspaceAwaitingAnswer", "task.workspaceRunningSession", "task.workspaceProjectTaskSummary",
  ];
  for (const key of keys) {
    assert.ok(zh.includes(`"${key}"`), `${key} missing in zh-CN`);
    assert.ok(en.includes(`"${key}"`), `${key} missing in en-US`);
  }
});
