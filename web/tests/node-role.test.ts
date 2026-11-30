import assert from "node:assert/strict";
import { test } from "vitest";
import { isWorkerNodeRole, normalizeNodeRole } from "../src/shared/nodeRole";

test("normalizeNodeRole maps current roles and legacy control", () => {
  assert.equal(normalizeNodeRole("controller"), "controller");
  assert.equal(normalizeNodeRole("control"), "controller", "旧主控的 legacy control 等价 controller");
  assert.equal(normalizeNodeRole("worker"), "worker");
  assert.equal(normalizeNodeRole("edge"), "edge");
});

test("normalizeNodeRole tolerates whitespace and case", () => {
  assert.equal(normalizeNodeRole("  Controller  "), "controller");
  assert.equal(normalizeNodeRole(" WORKER "), "worker");
  assert.equal(normalizeNodeRole("Edge"), "edge");
});

test("normalizeNodeRole treats empty and unknown values as unconfirmed", () => {
  for (const raw of [undefined, null as unknown as string, "", "   ", "admin", "gateway", "worker-x", "control-plane"]) {
    assert.equal(normalizeNodeRole(raw), "", `未知角色必须归为空串：${String(raw)}`);
  }
});

test("only worker hides the frontend entry", () => {
  assert.equal(isWorkerNodeRole("worker"), true);
  for (const role of ["controller", "edge", ""] as const) {
    assert.equal(isWorkerNodeRole(role), false, `${role || "unknown"} 必须保留前端入口`);
  }
});