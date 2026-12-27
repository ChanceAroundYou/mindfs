import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { readGoPackage } from "./go-source.mjs";
import { test } from "vitest";

// 2026-12-10 页面反复闪烁的回归守卫（G-XP）。
//
// 症状：relay 数据通道被中间层按空闲超时掐断后 WS 每几秒断一次。每次 onclose
// 都把 `fastReconnectUntil` 刷新到「现在」，重连退避形同虚设 → 断开/重连风暴；
// 而每次重连都走 ws.connected 的**全量**路径（重拉所有 root 的会话窗口 + 全量
// 会话列表）→ 界面一闪一卡。空闲会话还会收到只有 reset 的空流事件帧，客户端
// 据此丢掉瞬时尾巴再重建 —— 又一闪。
//
// 分工：ws.connected = 首次连上（全量），ws.reconnected = 断线恢复（增量、
// 只当前 root）；退避只在「刚打开就断」时才允许快车道。
const root = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

const manager = read("src/services/session/sessionConnectionManager.ts");
const handlers = read("src/app/realtimeWsHandlers.ts");
const streamHub = readGoPackage("server/internal/api");

const between = (src, startMarker, endMarker) => {
  const start = src.indexOf(startMarker);
  assert.ok(start >= 0, `missing marker: ${startMarker}`);
  const end = src.indexOf(endMarker, start);
  assert.ok(end > start, `missing end marker: ${endMarker}`);
  return src.slice(start, end);
};

test("reconnect backoff: fast lane is anchored at open time, not at close time", () => {
  // 快车道只服务「连接刚建立就被掐」这一种情况（服务器重启、对端秒断）。
  // 曾经这里写的是 Date.now() + 窗口：每次 onclose 都把窗口推到「现在」，
  // 于是 1s→2s→4s 的指数退避永远走不到，网络抖动就是重连风暴。
  assert.match(
    manager,
    /this\.fastReconnectUntil = this\.lastOpenAt \+ this\.fastReconnectWindowMs;/,
  );
  assert.match(manager, /this\.lastOpenAt = Date\.now\(\);/);
});

test("reconnect backoff: watchdog/probe reconnects do not refresh the fast lane", () => {
  const body = between(manager, "private reconnectNow()", "private probeConnection()");
  assert.doesNotMatch(body, /fastReconnectUntil\s*=/);
});

test("reconnect backoff: queued reconnect is never preempted by lifecycle/visibility events", () => {
  // 焦点/可见性事件会走 ensureConnection，3 秒看门狗走 ensureReconnectLoop；
  // 两条路都必须在「已有排队中的重连」时让位，否则退避被抢跑成 0。
  const ensureConnection = between(manager, "private ensureConnection()", "private ensureReconnectLoop()");
  const ensureLoop = between(manager, "private ensureReconnectLoop()", "private reconnectNow()");
  for (const [name, body] of [
    ["ensureConnection", ensureConnection],
    ["ensureReconnectLoop", ensureLoop],
  ]) {
    assert.match(body, /if \(this\.reconnectTimer !== null\) return;/, `${name} must defer to the queued reconnect`);
  }
});

test("reconnect: an already-OPEN socket only re-announces when the root actually changed", () => {
  // connect() 被 effect / 事件重复调用是常态；socket 还开着、节点也没变时再发
  // ws.reconnected，会让上层把当前会话整份重拉一遍 —— 那就是「什么都没干也闪」。
  assert.match(manager, /const rootChanged = rootId !== this\.rootId;/);
  assert.match(
    manager,
    /if \(rootChanged\) \{\s*this\.handlers\.emit\(\{ type: this\.hasConnected \? "ws\.reconnected" : "ws\.connected" \}\);\s*\}/,
  );
});

test("reconnect: application probe runs at 30s, relying on the server protocol ping", () => {
  assert.match(manager, /private readonly appProbeIntervalMs = 30000;/);
});

test("ws.connected does the full refresh; ws.reconnected only patches the current view", () => {
  const connected = between(handlers, '"ws.connected":', '"ws.reconnected":');
  assert.match(connected, /void refreshManagedRoots\(\);/);
  assert.match(connected, /scheduleMultiProjectSessionReload\(\)/);

  const reconnected = between(handlers, '"ws.reconnected":', '"ws.closed":');
  // 项目表轻、且掉线期间只会错过一次 root.changed，必须补拉。
  assert.match(reconnected, /void refreshManagedRoots\(\);/);
  // 但「重拉所有项目的会话列表」「重放所有 root 的记忆会话」只属于首连：
  // 每一次网络抖动都跑这两条，就是跨节点几百 KB × 每个 root 的重复流量。
  assert.doesNotMatch(reconnected, /scheduleMultiProjectSessionReload\(\)/);
  assert.match(reconnected, /replayTargetsForAllRoots\(currentRootIdRef\.current\)/);
});

test("idle WS replay sends no empty reset frame", () => {
  // 空闲会话挂上 WS 时没有在途回合也没有待重放事件；只带 reset 的空帧会让
  // 客户端丢掉瞬时尾巴再重建（闪一下）。在途回合即使事件已截断，也需要首帧恢复活动摘要。
  assert.match(streamHub, /if step\.live \{\s*return\s*\}\s*var resp WSResponse/);
  assert.match(streamHub, /if first \{\s*resp = buildSessionStreamBatchResponse\(rootID, sessionKey, step\.events, true\)/);
});
