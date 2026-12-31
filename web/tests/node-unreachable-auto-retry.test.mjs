import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

const read = (rel) => readFileSync(new URL(rel, import.meta.url), "utf8");

// 节点恢复后「连不上」的标记必须自己消失：三处数据面（工作台任务、托管根、多项目会话）
// 都在失败后按退避节奏自动重拉，成功即重置节奏。只靠用户手动刷新或 WS 事件会让
// 离线提示在恢复后继续挂着 —— 安卓端「一直提示 hasee 不在线」就是这个。
test("useNodeRetry 在卸载时清掉未执行的重试", () => {
  const hook = read("../src/hooks/useNodeRetry.ts");
  assert.match(hook, /new NodeRetryTimer\(\)/);
  assert.match(hook, /useEffect\(\(\) => \(\) => \{[^}]*\.clear\(\)/, "卸载要清掉计时器");
});

test("工作台扇出失败后自动重试，成功即清", () => {
  const board = read("../src/app/useWorkspaceBoard.ts");
  assert.match(board, /useNodeRetry/);
  assert.match(board, /if \(failures\.current\.size\) \{[\s\S]{0,100}?nodeRetry\.schedule\(/, "仍有失败节点时要排下一次重试");
  assert.match(board, /\.reset\(\)/, "全部成功要重置退避节奏");
  assert.match(board, /setLocalToken/, "重试通过重跑扇出实现");
});

test("托管根拉取失败后自动重试，成功即清节点离线标记", () => {
  const roots = read("../src/app/useRootReads.ts");
  assert.match(roots, /useNodeRetry/);
  assert.match(roots, /reportNodeLoadFailures\([\s\S]{0,240}?nodeRetry/, "失败收尾要把重试计时器接上");
  assert.match(roots, /refreshManagedRootsRef/, "重试要重跑托管根拉取");

  const health = read("../src/app/managedRootNodeHealth.ts");
  assert.match(health, /failures\.length > 0\) retry\.schedule\(reload\)/, "仍有失败要排下一次重拉");
  assert.match(health, /retry\.reset\(\)/, "全部成功要重置退避节奏");
});

test("节点面板的离线徽标随恢复自动消失", () => {
  const panel = read("../src/components/account/useNodeManagerPanel.ts");
  assert.match(panel, /useNodeRetry/);
  assert.match(panel, /anyOffline[\s\S]{0,120}?\.schedule\(/);
  assert.match(panel, /\.reset\(\)/);
});

test("多项目会话拉取失败后自动重试，恢复后不再显示不可达", () => {
  const sessions = read("../src/app/useMultiProjectSessions.ts");
  assert.match(sessions, /retries.current.get\(flightKey\) \?\? new NodeRetryTimer/);
  assert.match(sessions, /for \(const timer of retries.current.values\(\)\) timer.clear\(\)/);
  assert.match(sessions, /failedNids\.size > 0[\s\S]{0,240}?\.schedule\(/);
  assert.match(sessions, /loadMultiProjectSessionGroupsRef/);
  assert.match(sessions, /\.reset\(\)/);
});
