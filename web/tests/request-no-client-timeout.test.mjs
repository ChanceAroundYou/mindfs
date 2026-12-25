import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

test("request-no-client-timeout", async () => {
// 2026-12-23 用户明确要求放开前端请求时限：释放 Agent 会话（/api/agents/release-idle）、
// fork 会话（/api/sessions/fork）等用户显式触发的长操作不得被客户端 deadline 提前判失败。
//
// 纯源码守卫，不依赖浏览器/网络。
const read = (rel) => fs.readFileSync(path.resolve(import.meta.dirname, "..", rel), "utf8");

const netApi = read("src/services/net/api.ts");
assert.doesNotMatch(
  netApi,
  /NODE_REQUEST_TIMEOUT_MS|LOCAL_REQUEST_TIMEOUT_MS|RequestTimeoutError|fetchWithDeadline|withRequestDeadline/,
  "shared fetch layer must not attach any client-side request deadline",
);

const agentMemory = read("src/services/agent/agentMemory.ts");
assert.match(
  agentMemory,
  /appPath\("\/api\/agents\/release-idle", nodeId\)/,
  "release-idle must still target the project's node explicitly",
);
assert.doesNotMatch(
  agentMemory,
  /signal:|AbortSignal\.timeout|timeout/i,
  "释放 Agent 会话 must remain unlimited on the client",
);

const sessionApi = read("src/services/session/sessionApi.ts");
const forkAt = sessionApi.indexOf("export async function forkSession(");
assert.ok(forkAt >= 0, "forkSession must exist in sessionApi.ts");
const forkBody = sessionApi.slice(forkAt, forkAt + 1200);
assert.match(forkBody, /appURL\("\/api\/sessions\/fork", undefined, nodeId\)/, "fork must target the session's node");
assert.doesNotMatch(
  forkBody,
  /signal:|AbortSignal\.timeout|timeout/i,
  "fork 会话 must remain unlimited on the client",
);

const replyingPoll = read("src/app/useReplyingSessionPoll.ts");
assert.doesNotMatch(
  replyingPoll,
  /apiProtectedJSON<any>\(waitURL, \{\}, \d+\)/,
  "long-poll wait must not pass a client deadline override",
);

const fileReload = read("src/components/file/useFileEditorReload.ts");
assert.doesNotMatch(
  fileReload,
  /timeoutMs:/,
  "手动重载文件 must not impose a request timeout",
);

console.log("request-no-client-timeout.test.mjs: OK");
});
