import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";
import { test } from "vitest";

// G-SP / G-TJ：收展只有一个按钮、三种状态。默认全收；第一次点开最新 3 个；
// 第二次全展开；第三次收回。运行链不参与；选中会话只在切换时一次性展开到可见。
function loadModeModule() {
  const sourcePath = path.resolve(
    import.meta.dirname,
    "../src/components/session/sessionChildTreeMode.ts",
  );
  const source = fs.readFileSync(sourcePath, "utf8");
  const compiled = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const sandbox = { exports: {}, module: { exports: {} } };
  vm.runInNewContext(compiled, sandbox, { filename: sourcePath });
  return sandbox.exports;
}

const mode = loadModeModule();

test("the only child-tree control cycles collapsed → recent three → all → collapsed", () => {
  assert.equal(mode.childTreeMode({}, "parent"), 0, "没有显式状态时一律全收");
  assert.equal(mode.nextChildMode(0, 9), 1);
  assert.equal(mode.nextChildMode(1, 9), 2, "子会话多到单下箭头装不下时才进全展开");
  assert.equal(mode.nextChildMode(1, 4), 2);
  assert.equal(mode.nextChildMode(1, 3), 0, "3 条已经是全部，下一次直接收起");
  assert.equal(mode.nextChildMode(1, 2, true), 2, "还有下一页时单下箭头仍未铺全");
  assert.equal(mode.nextChildMode(2, 9), 0);
  assert.equal(mode.childTreeMode({ parent: 1 }, "parent"), 1);
  assert.equal(mode.childTreeMode({ parent: 99 }, "parent"), 0, "非法状态回落为全收");
});

test("recent mode renders the three newest loaded children regardless of source order", () => {
  const children = [
    { key: "old", updated_at: "2026-11-01T00:00:00Z" },
    { key: "newest", updated_at: "2026-11-29T00:00:00Z" },
    { key: "middle", updated_at: "2026-11-28T00:00:00Z" },
    { key: "second", updated_at: "2026-11-28T12:00:00Z" },
  ];
  assert.equal(mode.visibleChildSessions(children, 0).length, 0, "全收档一行子会话都不铺");
  assert.deepEqual(
    Array.from(mode.visibleChildSessions(children, 1), (row) => row.key),
    ["newest", "second", "middle"],
  );
  assert.equal(mode.visibleChildSessions(children, 2), children, "all 模式原样返回全部已加载子会话");
});
