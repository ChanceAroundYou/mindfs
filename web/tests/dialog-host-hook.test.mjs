import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

test("dialog-host-hook", async () => {
const hook = fs.readFileSync(path.resolve(import.meta.dirname, "../src/hooks/useDialogHost.ts"), "utf8");
const host = fs.readFileSync(path.resolve(import.meta.dirname, "../src/components/shell/DialogHost.tsx"), "utf8");

assert.match(hook, /dialogService\.subscribe/);
assert.match(hook, /dialogService\.dismiss\(\)/);
assert.match(hook, /dialogService\.resolve\(value\)/);
assert.match(hook, /useBackLayer\(!!request, dismiss\)/);
assert.match(hook, /request\.kind === "confirm"/);
assert.match(host, /useDialogHost\(\)/);
assert.doesNotMatch(host, /services\/dialog/);

// 应用弹窗必须和工作树面板 portal 到同一个 body 层级：面板 portal 的 z=90 是
// body 级堆叠上下文，弹窗留在 #root（移动端 position:fixed）里时再高的 z 也会被盖住。
// 具体层级走 shared/layers，必须高于设置页（1100）。
assert.match(host, /createPortal\(/);
assert.match(host, /document\.body/);
assert.match(host, /zIndex: Z_LAYER\.dialog/);

console.log("dialog host hook contract ok");
});
