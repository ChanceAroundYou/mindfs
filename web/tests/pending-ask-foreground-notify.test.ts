import { expect, it } from "vitest";
import { hasNewLocalActionApproval } from "../src/shared/pendingAskTypes";
import type { PendingAskBuckets } from "../src/shared/pendingAskTypes";

const item = (id: string, kind = "approval", source = "action_gate") =>
  ({ id, kind, source } as const);
it("reports only newly appeared local action approvals after the first successful snapshot", () => {
  const before: PendingAskBuckets = { self: { asks: [item("old")] }, remote: { asks: [] } };
  expect(hasNewLocalActionApproval(before, { self: { asks: [item("old"), item("new")] } }, "self")).toBe(true);
  expect(hasNewLocalActionApproval(before, { self: { asks: [item("old")] }, remote: { asks: [item("new")] } }, "self")).toBe(false);
  expect(hasNewLocalActionApproval(before, { self: { asks: [item("old"), item("q", "question", "router")] } }, "self")).toBe(false);
  expect(hasNewLocalActionApproval(before, { self: { asks: [item("old"), item("running", "progress")] } }, "self")).toBe(false);
  expect(hasNewLocalActionApproval({}, { self: { asks: [item("existing")] } }, "self")).toBe(false);
  expect(hasNewLocalActionApproval(before, { self: { asks: [item("new")] } }, "")).toBe(false);
  expect(hasNewLocalActionApproval(before, {}, "self")).toBe(false);
});
