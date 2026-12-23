import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

test("external-session-import-deadline", async () => {
// 外部会话导入是**长任务**，不能设客户端请求超时。
//
// 实测（2026-10-19，pc-win / codex）：`算法优化` 的 rollout 105 MB、`理论讨论` 160 MB，
// 服务端要整份解析再逐条写 SQLite，耗时随转录大小走。
//
// 客户端超时判失败只是表层：abort 会取消服务端请求 context，块流从此写不进去 —— 会话
// 进了列表却只有行没有正文（见 G-Q「空壳行」）。因此导入端点不挂任何客户端 deadline。
//
// 纯源码守卫，不依赖浏览器/网络。

// read: web/ 相对（import.meta.dirname 是 web/tests）
const read = (rel) => fs.readFileSync(path.resolve(import.meta.dirname, "..", rel), "utf8");
const sessionImportApi = read("src/services/session/sessionExternalApi.ts");
const netApi = read("src/services/net/api.ts");

// 两个导入端点都不带 signal / timeout。
assert.doesNotMatch(
  sessionImportApi,
  /IMPORT_REQUEST_TIMEOUT_MS|AbortSignal\.timeout|signal:/,
  "external session import must not impose a client-side request timeout",
);

// 共享请求层也不得给导入注入跨节点 deadline。
assert.doesNotMatch(
  netApi,
  /NODE_REQUEST_TIMEOUT_MS|fetchWithDeadline|AbortController/,
  "protectedJSON must not attach a client-side timeout to cross-node requests",
);

console.log("external-session-import-deadline.test.mjs: OK");
});
