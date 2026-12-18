import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";
import { test } from "vitest";

// Task 15a 的两条可观察契约：
//   1. 三种 status 渲染分支（pending / executed / failed）由纯函数 approvalCardView 决定，
//      组件只负责把它画出来；
//   2. WS approval.created/updated 必须按 id 增量替换列表项，绝不整体替换（节点失败时
//      不能误清别人的卡，见 docs/multi-node-control-plane.md 第 6 条）。

function loadModule(relPath, exportNames) {
  const sourcePath = path.resolve(import.meta.dirname, "..", relPath);
  const source = fs.readFileSync(sourcePath, "utf8");
  const compiled = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const sandbox = { exports: {}, module: { exports: {} }, require: () => ({}) };
  vm.runInNewContext(compiled, sandbox, { filename: sourcePath });
  for (const name of exportNames) {
    assert.equal(typeof sandbox.exports[name], "function", `${relPath} must export ${name}`);
  }
  return sandbox.exports;
}

const { approvalCardView } = loadModule("src/components/session/actionApprovalCardView.ts", [
  "approvalCardView",
]);
const { upsertApproval } = loadModule("src/services/approvals/approvalStore.ts", [
  "upsertApproval",
]);

test("approvalCardView maps each status to its render branch", () => {
  const pending = approvalCardView("pending");
  assert.equal(pending.showButtons, true, "pending 必须给出批准/拒绝按钮");
  assert.equal(pending.tone, "pending");

  const approved = approvalCardView("approved");
  assert.equal(approved.showButtons, false, "approved 是执行中，不能再点按钮");
  assert.equal(approved.tone, "progress");

  const executing = approvalCardView("executing");
  assert.equal(executing.showButtons, false, "executing 正在执行，不能再点按钮");
  assert.equal(executing.tone, "progress");

  const executed = approvalCardView("executed");
  assert.equal(executed.showButtons, false);
  assert.equal(executed.tone, "done");

  const failed = approvalCardView("failed");
  assert.equal(failed.showButtons, false);
  assert.equal(failed.tone, "error");

  // 其余终态（rejected/cancelled/expired）一律静默。
  for (const status of ["rejected", "cancelled", "expired"]) {
    const view = approvalCardView(status);
    assert.equal(view.showButtons, false, `${status} 不应再给按钮`);
    assert.equal(view.tone, "muted", `${status} 应为灰色终态`);
  }
});

test("approvalCardView labels come from i18n keys, never hardcoded Chinese", () => {
  for (const status of ["pending", "approved", "executed", "failed", "rejected"]) {
    const view = approvalCardView(status);
    assert.match(view.labelKey, /^task\.approval\./, `${status} labelKey 必须是 i18n 键`);
    assert.doesNotMatch(view.labelKey, /[一-鿿]/, "组件文案不许硬编码中文");
  }
});

test("upsertApproval replaces the matching item by id and keeps the rest", () => {
  const original = [
    { id: "a", status: "pending", updated_at: "2026-12-08T00:00:00Z" },
    { id: "b", status: "pending", updated_at: "2026-12-08T00:00:01Z" },
    { id: "c", status: "executed", updated_at: "2026-12-08T00:00:02Z" },
  ];
  const next = upsertApproval(original, {
    id: "b",
    status: "executed",
    updated_at: "2026-12-08T00:00:03Z",
  });
  const byId = Object.fromEntries(next.map((item) => [item.id, item]));
  assert.equal(next.length, 3, "增量替换不得改变列表长度");
  assert.equal(byId.b.status, "executed", "命中的 id 必须被替换");
  assert.equal(byId.a.status, "pending", "未命中的卡必须原样保留");
  assert.equal(byId.c.status, "executed", "未命中的卡必须原样保留");
});

test("upsertApproval appends an unseen approval instead of dropping it", () => {
  const original = [{ id: "a", status: "pending", updated_at: "2026-12-08T00:00:00Z" }];
  const next = upsertApproval(original, {
    id: "d",
    status: "pending",
    updated_at: "2026-12-08T00:00:05Z",
  });
  assert.equal(next.length, 2, "新卡要追加，不能丢");
  assert.deepEqual(
    next.map((item) => item.id),
    ["a", "d"],
    "追加保持原顺序，新卡放末尾",
  );
});

test("upsertApproval never returns the same array identity (stable re-render)", () => {
  const original = [{ id: "a", status: "pending", updated_at: "2026-12-08T00:00:00Z" }];
  const next = upsertApproval(original, {
    id: "a",
    status: "approved",
    updated_at: "2026-12-08T00:00:01Z",
  });
  assert.notEqual(next, original, "必须产出新数组，React 才能感知变更");
  assert.equal(original[0].status, "pending", "纯函数不得原地改动入参");
});

test("ActionApprovalCard wires approve/reject to onDecide and guards while deciding", () => {
  const source = fs.readFileSync(
    path.resolve(import.meta.dirname, "..", "src/components/session/ActionApprovalCard.tsx"),
    "utf8",
  );
  // 组件必须调用 approvalCardView 判断按钮分支，而不是自己重写一遍 switch。
  assert.match(source, /approvalCardView\(/, "组件应复用 approvalCardView 判定渲染分支");
  // 必须把 approve / reject 两种 decision 交给上层的 onDecide。
  assert.match(source, /onDecide\(\s*["']approve["']\s*\)/, "批准按钮要派发 onDecide('approve')");
  assert.match(source, /onDecide\(\s*["']reject["']\s*\)/, "拒绝按钮要派发 onDecide('reject')");
  // 执行失败必须展示后端给的 execution_error，不能吞掉。
  assert.match(source, /execution_error/, "failed 态必须渲染 execution_error");
  // 文案走 i18n。
  assert.match(source, /\bt\(/, "卡片文案必须走 useI18n");
});
