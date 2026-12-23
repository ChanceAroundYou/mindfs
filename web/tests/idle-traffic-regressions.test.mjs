import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

// 2026-12-10 外网流量收敛的回归守卫（G-XQ）。
//
// 空闲时这些请求没有任何信息增量：replying-sessions 快照每次相同、控制面
// /changes 每次都是空回包。长轮询只在「当前没有任何会话在跑」时启用；有会话在跑
// 立刻回到 5 秒轮询保证完成/蓝灯及时。
const root = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

const poll = read("src/app/useReplyingSessionPoll.ts");
const syncRuntime = read("../server/internal/controlsync/runtime.go");
const syncMode = read("../server/internal/controlsync/mode.go");
const transferPoller = read("../server/app/transfer_poller.go");

test("replying-sessions polling uses the long poll when idle, with a single flight", () => {
  assert.match(poll, /\/api\/replying-sessions\/wait\?timeout=25/);
  // 客户端不设请求超时（用户 2026-12-23 要求放开）；等待时长由服务端 timeout=25 控制。
  assert.match(poll, /apiProtectedJSON<any>\(waitURL, \{\}\)/);
  assert.doesNotMatch(poll, /apiProtectedJSON<any>\(waitURL, \{\}, \d+\)/);
  // 有会话在跑时仍走 5s 轮询：完成/蓝灯要及时。
  assert.match(poll, /const useWait = !anyActive && !waitUnsupportedRef\.current\.has\(nid\);/);
  // 旧节点没有 /wait：一次 404 之后这个节点永久回落，不再反复试。
  assert.match(poll, /error\.status !== 404/);
  assert.match(poll, /waitUnsupportedRef\.current\.add\(nid\);/);
  // 单飞：长轮询在途时 5s 定时器不得再叠一条。
  assert.match(poll, /if \(replyRefreshInFlightRef\.current\) \{/);
  assert.match(poll, /replyRefreshInFlightRef\.current = true;/);
});

test("control-plane replica polling is slowed to 10s", () => {
  // 稳态下 /changes 每次都是空回包；5s 一条是纯心跳开销。控制面不是实时流，
  // 10s 追平延迟无感。探活节奏保持不变：那是「主节点失联后 ≤30s 切本地模式」
  // 的时延预算，不能为了省请求去动它。
  assert.match(syncRuntime, /DefaultReplicaInterval = 10 \* time\.Second/);
  assert.match(syncMode, /ProbeInterval\s+= 10 \* time\.Second/);
  // 交接查询是「有没有指定我继任」，人驱动、低频；5s 是每节点每天 ~1.7 万次空请求。
  assert.match(transferPoller, /const transferPollInterval = 15 \* time\.Second/);
});