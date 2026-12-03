// 用宽松版 assert：被测值由 `vm.runInNewContext` 里的生产模块产出，数组/对象带的是
// sandbox 那侧的 prototype。`node:assert/strict` 的 deepEqual 会因原型不同报
// “same structure but not reference-equal”，这里比的是结构而不是身份。
import assert from "node:assert";
import { test } from "vitest";
import { readdirSync, statSync } from "./source-map-fs.mjs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import vm from "node:vm";
import { rawReadFileSync, WEB_ROOT } from "./source-map.mjs";
import { createSessionWrites } from "./sessionWritesHarness.mjs";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

function walkSource(dir, out = []) {
  for (const entry of readdirSync(dir)) {
    const file = path.join(dir, entry);
    if (statSync(file).isDirectory()) walkSource(file, out);
    else if (/\.(tsx?|mjs)$/.test(file)) out.push(file);
  }
  return out;
}

function transpile(file) {
  const sourcePath = path.join(WEB_ROOT, file);
  const compiled = ts.transpileModule(rawReadFileSync(sourcePath, "utf8"), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const sandbox = {
    exports: {},
    module: { exports: {} },
    require(specifier) {
      if (String(specifier).includes("sessionListMerge")) return mergeExports;
      throw new Error(`Unexpected module import: ${specifier}`);
    },
  };
  vm.runInNewContext(compiled, sandbox, { filename: sourcePath });
  return sandbox.exports;
}

let mergeExports = null;
function loadMerge() {
  if (!mergeExports) mergeExports = transpile("src/services/session/sessionListMerge.ts");
  return mergeExports;
}
function loadWrites() {
  loadMerge();
  return transpile("src/app/appSessionWrites.ts");
}

function item(key, overrides = {}) {
  return { key, session_key: key, root_id: "r1", updated_at: "2026-01-01T00:00:00Z", ...overrides };
}

test("session merge/pin: mergeIncoming 并入而不整体替换（跨节点/旁路失败不误清）", () => {
  const writes = createSessionWrites({
    read: () => [item("a", { _nodeId: "n1", updated_at: "2026-01-01T00:00:01Z" }), item("b", { _nodeId: "n2" })],
    write: (next) => { result = next; },
  });
  let result = [];
  writes.mergeIncoming([item("a", { _nodeId: "n1", name: "new-a", updated_at: "2026-01-01T00:00:02Z" })]);
  const keys = result.map((x) => `${x._nodeId}::${x.key}`);
  assert.deepEqual(keys.sort(), ["n1::a", "n2::b"]);
  assert.equal(result.find((x) => x.key === "a").name, "new-a");
});

test("session merge/pin: replacePage 以空基线合并并重盖置顶快照", () => {
  const { applyPinnedSnapshotToSessions } = loadMerge();
  let result = [];
  const writes = createSessionWrites({
    read: () => [item("old")],
    write: (next) => { result = next; },
    applyPins: (items, rootId) => applyPinnedSnapshotToSessions(items, rootId, ["b"], new Map([["b", "2026-01-02T00:00:00Z"]])),
  });
  writes.replacePage([item("a", { updated_at: "2026-01-01T00:00:02Z" }), item("b", { updated_at: "2026-01-01T00:00:01Z" })], "r1");
  assert.deepEqual(result.map((x) => x.key), ["b", "a"]);
  assert.equal(result[0].pinned_at, "2026-01-02T00:00:00Z");
  assert.ok(!result.some((x) => x.key === "old"));
});

test("session merge/pin: mergePage 并入既有列表后重盖置顶快照", () => {
  const { applyPinnedSnapshotToSessions } = loadMerge();
  let result = [];
  const writes = createSessionWrites({
    read: () => [item("c", { updated_at: "2026-01-01T00:00:03Z" })],
    write: (next) => { result = next; },
    applyPins: (items, rootId) => applyPinnedSnapshotToSessions(items, rootId, ["b"], new Map([["b", "2026-01-02T00:00:00Z"]])),
  });
  writes.mergePage([item("b", { updated_at: "2026-01-01T00:00:01Z" })], "r1");
  assert.deepEqual(result.map((x) => x.key), ["b", "c"]);
});

test("session merge/pin: replacePageKeepContext 继承旧 context_window 且重盖置顶", () => {
  const { applyPinnedSnapshotToSessions } = loadMerge();
  let result = [];
  const old = [item("a", { context_window: { totalTokens: 42, modelContextWindow: 100 } })];
  const writes = createSessionWrites({
    read: () => old,
    write: (next) => { result = next; },
    applyPins: (items, rootId) => applyPinnedSnapshotToSessions(items, rootId, [], new Map()),
  });
  writes.replacePageKeepContext([item("a", { updated_at: "2026-01-01T00:00:05Z" })], "r1");
  assert.deepEqual(result[0].context_window, { totalTokens: 42, modelContextWindow: 100 });
});

test("session merge/pin: patchItems 保序、只改命中项", () => {
  let result = [];
  const writes = createSessionWrites({
    read: () => [item("a", { updated_at: "2026-01-01T00:00:02Z" }), item("b", { updated_at: "2026-01-01T00:00:01Z" })],
    write: (next) => { result = next; },
  });
  writes.patchItems((x) => x.key === "b", (x) => ({ ...x, name: "patched" }));
  assert.deepEqual(result.map((x) => x.key), ["a", "b"]);
  assert.equal(result[1].name, "patched");
  assert.equal(result[0].name, undefined);
});

test("session merge/pin: canonicalPatch 未推进时返回原列表，推进时重排", () => {
  const w = loadWrites();
  const base = [item("a", { updated_at: "2026-01-01T00:00:01Z" }), item("b", { updated_at: "2026-01-01T00:00:02Z" })];
  const noChange = w.writeCanonicalPatch(base, (x) => x.key === "a", (x) => x);
  assert.strictEqual(noChange, base, "未推进必须返回原列表（否则每帧事件都白渲染一次）");
  const advanced = w.writeCanonicalPatch(base, (x) => x.key === "a", (x) => ({ ...x, updated_at: "2026-01-01T00:00:03Z" }));
  assert.notStrictEqual(advanced, base);
  assert.deepEqual(advanced.map((x) => x.key), ["a", "b"]);
});

test("session merge/pin: removeItems 与 clearPage", () => {
  let result = null;
  const writes = createSessionWrites({
    read: () => [item("a"), item("b")],
    write: (next) => { result = next; },
  });
  writes.removeItems((x) => x.key === "a");
  assert.deepEqual(result.map((x) => x.key), ["b"]);
  writes.clearPage();
  assert.deepEqual(result, []);
});

test("架构守卫: setSessions 只允许在 useAppSessionListState.ts 内出现", () => {
  const offenders = [];
  for (const file of walkSource(path.join(root, "web/src"))) {
    const rel = path.relative(root, file).split(path.sep).join("/");
    if (rel === "web/src/app/useAppSessionListState.ts") continue;
    const text = rawReadFileSync(file, "utf8");
    if (/\bsetSessions\b/.test(text)) offenders.push(rel);
  }
  assert.deepEqual(offenders, [], `setSessions 越界写入:\n${offenders.join("\n")}`);
});
