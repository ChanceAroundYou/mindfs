import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

test("workspace-new-task-freshness", () => {
  // 工作台看不见「扇出快照之后才出现的任务」。
  //
  // 实测（2026-12-23，隔离实例 + 线上同款 dist）：登录前就存在的任务，首屏工作台
  // 正常显示（挂载期发了 3 次 /api/tasks/overview）；登录之后才建的任务，默认视图
  // 一直空着 —— 切到看板再切回来、或刷新页面才看得见。成因不是首屏竞态：
  // 工作台的卡来自扇出快照，快照发出即冻结；之后到的任务不在快照里，
  // getLiveTask 换不到它的内容，而 task.updated 只就地换卡内容（refreshToken
  // 只由刷新按钮驱动），于是这张卡永远不出现。
  //
  // 判据：本机**第一次**见到某个 task id 时，重拉一次扇出；已知的卡继续走就地更新。
  const board = readFileSync(new URL("../src/app/useTaskBoard.ts", import.meta.url), "utf8");
  const rt = readFileSync(new URL("../src/app/realtimeWsTaskHandlers.ts", import.meta.url), "utf8");

  assert.match(
    board,
    /const unseenTask = accepted\.some\(\s*\(detail\) => !taskDetailsByIdRef\.current\[String\(detail\.task\.id\)\],\s*\);/,
    "applyTaskDetails must decide 'this client has never seen this task' from the snapshot ref",
  );

  // 顺序就是判据的一部分：快照 ref 一旦被覆盖，「没见过」永远为假。
  const unseenAt = board.indexOf("const unseenTask = accepted.some(");
  const snapshotAt = board.indexOf("taskDetailsByIdRef.current = nextSnapshot;");
  assert.ok(unseenAt >= 0 && snapshotAt > unseenAt,
    "the unseen check must run before taskDetailsByIdRef is overwritten");

  assert.match(
    board,
    /if \(unseenTask && workspaceOpenRef\.current\) \{\s*\n\s*workspaceBoardRefreshRef\.current\?\.\(\);\s*\n\s*\}/,
    "a first-seen task must ask for one workspace fan-out, and only while the workspace is open",
  );

  // 风暴防线还在：推送侧仍然只为「归档态变化」重拉，不改成每条 task.updated 各扇出一次。
  assert.match(
    rt,
    /if \(archivedBefore !== archivedAfter\) \{[\s\S]*?refreshWorkspaceBoard\(\);/,
    "the push handler keeps refreshing only on an archive-state change",
  );
  assert.match(
    board,
    /不要\*\*挂到 WS 的 task\.updated 上/,
    "the per-push fan-out prohibition must stay documented where refreshWorkspaceBoard lives",
  );
});