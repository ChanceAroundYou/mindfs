import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "vitest";

const root = resolve(fileURLToPath(import.meta.url), "../..");
const read = (path) => readFileSync(resolve(root, path), "utf8");

test("session selection writes the deep-link node into the URL", () => {
  const selection = read("src/app/useSessionSelection.ts");
  assert.match(selection, /urlNode\?: string \| null/);
  assert.match(
    selection,
    /replaceURLState\(\{[\s\S]{0,400}?node:[\s\S]{0,120}?options\?\.urlNode[\s\S]{0,200}?\}\)/,
  );
});

test("bootstrap passes the parsed URL node into session selection", () => {
  const init = read("src/app/useAppInit.ts");
  assert.match(
    init,
    /handleSelectSessionRef\.current\?\.\([\s\S]{0,900}?urlNode:[\s\S]{0,80}?urlNode/,
  );
});

test("managed-roots fallback defers to an explicit URL session", () => {
  const roots = read("src/app/useManagedRoots.ts");
  assert.match(roots, /import \{[^\n]*readURLState/);
  assert.match(
    roots,
    /const url = readURLState\(\);[\s\S]{0,500}?url\.session[\s\S]{0,300}?url\.root[\s\S]{0,300}?nextRootIds\.includes\(url\.root\)[\s\S]{0,400}?return;[\s\S]{0,100}?const lastRoot = loadLastRootId\(\);/,
  );
  assert.match(
    roots,
    /url\.session[\s\S]{0,500}?currentRootIdRef\.current = url\.root[\s\S]{0,200}?currentRootNodeIdRef\.current = url\.node/,
  );
});
