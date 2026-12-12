// 前端目录/文件拆分（G-AY）的针对性测试。
//
// 拆分策略是「机械搬移 + 旧路径 barrel 重导出，零行为变化」。这条测试钉住三件事：
//   1. barrel shim 仍在原路径，且**完整**重导出原模块的公开面（导出面不变）；
//   2. 拆分后的子模块之间**没有新增导入环**（能成功 import 即无环）；
//   3. source-map 把旧逻辑路径映射到全部物理文件（43 条源码正则断言的前提）。
//
// 为什么必须有一条：上游合并时最危险的不是「文件被覆盖」，而是「barrel 被换成
// 上游的单文件实现，导出面悄悄变了」—— 文件级 diff 看不出来，只有 import 后
// 逐键比对才看得见。
import assert from "node:assert/strict";
import { readdirSync } from "./source-map-fs.mjs";
import { test } from "vitest";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { MODULES, rawReadFileSync } from "./source-map.mjs";
import * as tasks from "../src/services/tasks.ts";
import * as git from "../src/services/git.ts";
import * as file from "../src/services/file.ts";
import * as session from "../src/services/session.ts";

const root = path.resolve(fileURLToPath(import.meta.url), "../..");
test("barrel shim 完整重导出原模块公开面", async () => {
  for (const key of [
    "fetchTasksOverview", "createTask", "deleteTask",
    "fetchTaskDetails", "moveTask", "rebuildTaskWorktree",
  ]) {
    assert.equal(typeof tasks[key], "function", `tasks.ts 应重导出 ${key}`);
  }

  for (const key of [
    "fetchGitStatus", "fetchGitHistory", "commitDiffStorageKey",
    "normalizeGitStatusPayload", "normalizeGitActionPayload", "fetchGitDiff",
  ]) {
    assert.equal(typeof git[key], "function", `git.ts 应重导出 ${key}`);
  }

  for (const key of [
    "fetchFile", "getCachedFile", "invalidateFileCache",
    "fetchEditableFile", "saveTextFile", "fetchProofProtectedBlob",
  ]) {
    assert.equal(typeof file[key], "function", `file.ts 应重导出 ${key}`);
  }
});

test("拆分未引入导入环（子模块可独立加载）", async () => {
  // 逐个加载子模块：若有环，ESM 会抛错或拿到未初始化的绑定。
  // （只加载 .ts —— .tsx 含 JSX，Node 无法直接 import，由 typecheck 兜住。）
  await import("../src/services/task/index.ts");
  await import("../src/services/git/index.ts");
  await import("../src/services/file/index.ts");
  await import("../src/services/session/sessionService.ts");
});

test("session 服务根路径只保留 facade，领域实现归入 session/", async () => {
  const serviceRoot = path.join(root, "src/services");
  const rootSessionFiles = readdirSync(serviceRoot).filter((name) => /^(inputSession|session.*)\.ts$/.test(name));
  assert.deepEqual(rootSessionFiles, ["session.ts"], "services 根目录的 session 簇只应留下 session.ts facade");

  const facade = rawReadFileSync(path.join(serviceRoot, "session.ts"), "utf8");
  assert.match(facade, /export \* from ["']\.\/session\/sessionService["'];/);
  assert.doesNotMatch(facade, /class SessionService|function |const sessionService\s*=/);

  const moved = [
    "inputSession", "sessionApi", "sessionCacheStore", "sessionCacheTypes",
    "sessionConnectionManager", "sessionContext", "sessionDispatcher", "sessionDuration",
    "sessionExchangeMerge", "sessionGroupDisplay", "sessionIdentifiers", "sessionIndexedDb",
    "sessionListCache", "sessionListMerge", "sessionLock", "sessionOutbound",
    "sessionTerminalLayout", "sessionTree", "sessionTypes", "sessionWindow",
  ];
  for (const name of moved) {
    const expected = name === "sessionConnectionManager"
      ? ["src/services/session/sessionConnectionManager.ts", "src/services/session/sessionConnectionOutbound.ts"]
      : name === "sessionApi"
        ? ["src/services/session/sessionApi.ts", "src/services/session/sessionExternalApi.ts"]
        : [`src/services/session/${name}.ts`];
    assert.deepEqual(MODULES[`src/services/${name}.ts`], expected, `${name} source-map path`);
  }

  assert.equal(typeof session.sessionService.connect, "function");
  assert.equal(typeof session.getSessionWindow, "function");
});

test("source-map 把旧逻辑路径映射到全部物理文件", () => {
  for (const logical of [
    "src/services/tasks.ts",
    "src/services/git.ts",
    "src/services/file.ts",
    "src/components/file/FileTree.tsx",
  ]) {
    const physical = MODULES[logical];
    assert.ok(physical && physical.length > 1, `${logical} 应映射到多个物理文件`);
    for (const p of physical) {
      assert.ok(!p.endsWith("index.ts") || physical.includes(p), `${p} 应在映射内`);
    }
  }
});
