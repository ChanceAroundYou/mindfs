import assert from "node:assert/strict";
import { test } from "vitest";
import { readdirSync, statSync } from "./source-map-fs.mjs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { rawReadFileSync } from "./source-map.mjs";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

function walkSource(dir, out = []) {
  for (const entry of readdirSync(dir)) {
    const file = path.join(dir, entry);
    if (statSync(file).isDirectory()) walkSource(file, out);
    else if (/\.(tsx?|mjs)$/.test(file)) out.push(file);
  }
  return out;
}

test("架构守卫: setRootNodeMap 只允许在 rootNodeMapOwner.ts 和服务定义里出现", () => {
  const allowed = new Set([
    "web/src/app/rootNodeMapOwner.ts",
    "web/src/services/net/rootNode.ts",
  ]);
  const offenders = [];
  for (const file of walkSource(path.join(root, "web/src"))) {
    const rel = path.relative(root, file).split(path.sep).join("/");
    if (allowed.has(rel)) continue;
    const text = rawReadFileSync(file, "utf8");
    if (/\bsetRootNodeMap\b/.test(text)) offenders.push(rel);
  }
  assert.deepEqual(offenders, [], `setRootNodeMap 越界写入:\n${offenders.join("\n")}`);
});

test("rootNodeMapOwner 是 app 层唯一发布口（转发到 service 单例）", () => {
  const owner = rawReadFileSync(path.join(root, "web/src/app/rootNodeMapOwner.ts"), "utf8");
  assert.match(owner, /import\s*\{\s*setRootNodeMap\s*\}\s*from\s*"\.\.\/services\/net\/rootNode"/);
  assert.match(owner, /export function publishRootNodeMap\(record: Record<string, any>\): void \{\s*setRootNodeMap\(record\);\s*\}/);
});
