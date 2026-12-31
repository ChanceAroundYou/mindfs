import { test } from "vitest";
import assert from "node:assert/strict";
import { relative, resolve } from "node:path";
import { auditUI } from "../scripts/audit-ui.mjs";
import { SRC, walk, sourceFor, parsedFile } from "./naming-convention.test.mjs";

test("禁止跨文件复制长函数、内联样式或 SVG 路径", () => {
  const files = walk(SRC).map((file) => relative(SRC, file));
  const audit = auditUI(
    files,
    (file) => sourceFor(resolve(SRC, file)),
    (file, source) => parsedFile(resolve(SRC, file), source),
  );
  assert.ok(audit.counts.files > 0);
  assert.deepEqual(audit.violations, [], JSON.stringify(audit.violations));
}, 60000);
