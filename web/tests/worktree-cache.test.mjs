import { test } from "vitest";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { WEB_ROOT } from "./source-map.mjs";

test("共享 node_modules 时构建、测试和类型检查缓存留在各自工作树", () => {
  const read = (file) => readFileSync(resolve(WEB_ROOT, file), "utf8");
  for (const file of ["vite.config.ts", "vitest.config.ts"]) {
    assert.match(read(file), /cacheDir: path\.join\(webRoot, "\.vite"\)/);
  }
  const options = JSON.parse(read("tsconfig.json")).compilerOptions;
  assert.equal(options.incremental, true);
  assert.equal(options.noEmit, true);
  assert.equal(options.tsBuildInfoFile, undefined);
});
