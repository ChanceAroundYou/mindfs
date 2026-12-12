import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "vitest";

function read(rel) {
  return fs.readFileSync(path.resolve(process.cwd(), rel), "utf8");
}

test("已读回执搭现有轮询：不带独立轮询通道", () => {
  const poller = read("src/app/useReplyingSessionPoll.ts");
  assert.match(poller, /completed_read_since=/, "轮询必须带上已读回执游标（复用同一次请求）");
  assert.match(poller, /payload\?\.completedRead/, "轮询响应里要消费 completedRead 回执");
  assert.match(
    poller,
    /unreadCompletedRemoveBefore\(unreadKey\(read\.nodeId, read\.rootId, read\.sessionKey\), read\.readAt\)/,
    "其他设备读过的提示要在本机撤掉，且只撤回执之前那次完成",
  );
  assert.match(poller, /unreadCompletedPrune\(now\)/, "超过 6 小时的提示由轮询每帧修剪");
  assert.match(poller, /sessionService\.markCompletionRead/, "正在看的完成也要上报已读");
  assert.doesNotMatch(poller, /setInterval\([^)]*completed/i, "不许为已读状态另开轮询");
});

test("读取完成的入口都上报已读回执", () => {
  const selection = read("src/app/useSessionSelection.ts");
  assert.match(
    selection,
    /sessionService\.markCompletionRead\(targetRoot, key, nextNode\)/,
    "点开会话即已读（列表点击、深链恢复、看板跳转都汇聚到这里）",
  );

  const ws = read("src/app/realtimeWsHandlers.ts");
  assert.match(
    ws,
    /if \(viewing && !isChildSession && !isSilentTurn\) \{[\s\S]*?markCompletionRead/,
    "正看着的会话完成时也要把已读同步给其他设备",
  );
});

test("归档/删除会清掉本地完成提示", () => {
  const archive = read("src/app/useSessionArchive.ts");
  assert.match(
    archive,
    /if \(archived\) \{[\s\S]*?unreadCompletedRemove\(unreadKey\(sessionNodeId, rootID, affectedKey\)\)/,
    "归档及其子会话的完成提示必须立即消失",
  );
  assert.match(
    archive,
    /unreadCompletedRemove\(unreadKey\(sessionNodeId, rootID, deletedKey\)\)/,
    "删除的会话不能残留完成提示",
  );
});

test("完成提示 TTL 为 6 小时", () => {
  const source = read("src/shared/unreadCompleted.ts");
  assert.match(source, /UNREAD_COMPLETION_TTL_MS = 6 \* 60 \* 60 \* 1000/);
});