import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "vitest";

const root = resolve(fileURLToPath(import.meta.url), "../..");
const read = (path) => readFileSync(resolve(root, path), "utf8");

test("window refresh event module exposes the typed notifier and subscriber", () => {
  const source = read("src/services/session/sessionWindowRefresh.ts");
  assert.match(source, /reason: "manual_sync";/);
  assert.match(source, /export function notifySessionWindowRefresh\(event: SessionWindowRefreshEvent\): void/);
  assert.match(
    source,
    /export function subscribeSessionWindowRefresh\([\s\S]{0,200}?\): \(\) => void/,
  );
});

test("manual sync emits a refresh scoped by node, root and session", () => {
  const source = read("src/app/useSessionSyncAction.ts");
  assert.match(source, /if \(!synced \|\| result\.failure\) \{[\s\S]{0,200}?return;/);
  assert.match(
    source,
    /if \(!synced \|\| result\.failure\) \{[\s\S]{0,8000}?notifySessionWindowRefresh\(\{ rootId: rootID, sessionKey, nodeId, reason: "manual_sync" \}\)/,
  );
});

test("session window re-fetches the tail on refresh and keeps older pages", () => {
  const source = read("src/components/session/useSessionWindowing.ts");
  assert.match(source, /const \[refreshToken, setRefreshToken\] = useState\(0\);/);
  assert.match(
    source,
    /subscribeSessionWindowRefresh\(\(event\) => \{[\s\S]{0,400}?event\.rootId === rootId[\s\S]{0,200}?event\.sessionKey === sessionKey[\s\S]{0,200}?setRefreshToken/,
  );
  assert.match(source, /event\.nodeId === sessionNodeId/);
  assert.match(source, /const unsubscribe = subscribeSessionWindowRefresh/);
  assert.match(source, /return unsubscribe;/);
  assert.match(source, /\}, \[sessionKey, sessionNodeId, rootId, applyWindow, refreshToken\]\);/);
  assert.match(source, /applyWindow\(res, \{ keepOlder: true \}\);/);
});
