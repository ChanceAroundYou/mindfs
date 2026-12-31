import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";
import React from "react";
import { renderToString } from "react-dom/server";
import { test } from "vitest";

const root = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");
const plain = (value) => JSON.parse(JSON.stringify(value));

function loadModule(relPath, exportNames = [], mocks = {}) {
  const sourcePath = path.join(root, relPath);
  const source = fs.readFileSync(sourcePath, "utf8");
  const compiled = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2020,
      jsx: ts.JsxEmit.React,
    },
  }).outputText;
  const module = { exports: {} };
  const sandbox = {
    exports: module.exports,
    module,
    console,
    require: (id) => {
      if (id in mocks) return mocks[id];
      throw new Error(`unexpected require ${id} from ${relPath}`);
    },
  };
  // CommonJS 编译产物会重新赋值 module.exports，必须读回 module.exports。
  vm.runInNewContext(compiled, sandbox, { filename: sourcePath });
  for (const name of exportNames) {
    assert.equal(typeof module.exports[name], "function", `${relPath} must export ${name}`);
  }
  return module.exports;
}

test("pending ask per-node fanout tags each ask and isolates node failures", async () => {
  const calls = [];
  const appURL = (url, params, nodeId) => {
    calls.push({ url, params, nodeId });
    return `mock://${nodeId || "active"}${url}`;
  };
  const protectedJSON = async (url) => {
    if (url.includes("node-b")) throw new Error("node-b offline");
    return { pending_asks: [{ id: "ask_1", source: "action_gate", kind: "approval", root_id: "root-1" }] };
  };
  const taskPendingAsk = loadModule("src/services/task/pendingAsk.ts", [], {
    "../net/base": { appURL },
    "../net/api": { protectedJSON },
  });
  const service = loadModule("src/services/pendingAsks.ts", ["listPendingAsks", "fetchPendingAsksByNode", "answerGlobalPendingAsk"], {
    "./net/base": { appURL },
    "./net/api": { protectedJSON },
    "./task/pendingAsk": taskPendingAsk,
  });

  const updates = [];
  const results = await service.fetchPendingAsksByNode([
    { id: "node-a", name: "PC" },
    { id: "node-b", name: "FN" },
  ], (result) => updates.push(result));
  assert.equal(updates.length, 2, "each node result must be published before the fanout settles");
  assert.equal(results.length, 2);
  const a = results.find((r) => r.nodeId === "node-a");
  assert.equal(a.ok, true);
  assert.equal(a.asks.length, 1);
  assert.equal(a.asks[0]._nodeId, "node-a");
  assert.equal(a.asks[0]._nodeName, "PC");
  const b = results.find((r) => r.nodeId === "node-b");
  assert.equal(b.ok, false, "one failing node must not reject the fanout");
  assert.match(b.error, /node-b offline/);
  // 每个节点都显式带 nodeId 走 appURL，不能静默落到激活节点。
  assert.deepEqual(calls.map((c) => c.nodeId), ["node-a", "node-b"]);
  assert.ok(calls.every((c) => c.url === "/api/pending-asks"));
});

test("global pending answer uses unified endpoint, node path, and task-identical body", async () => {
  const requests = [];
  const appURL = (url, params, nodeId) => {
    requests.push({ url, nodeId });
    return `mock://${nodeId || "active"}${url}`;
  };
  const protectedJSON = async (url, init) => {
    requests[requests.length - 1].init = init;
    return { ask: { id: "ask_1", status: "rejected" } };
  };
  const taskPendingAsk = loadModule("src/services/task/pendingAsk.ts", [], {
    "../net/base": { appURL },
    "../net/api": { protectedJSON },
  });
  const service = loadModule("src/services/pendingAsks.ts", ["answerGlobalPendingAsk"], {
    "./net/base": { appURL },
    "./net/api": { protectedJSON },
    "./task/pendingAsk": taskPendingAsk,
  });
  const ask = { id: "ask/1", source: "action_gate", kind: "approval", root_id: "root-1", _nodeId: "node-a" };

  const result = await service.answerGlobalPendingAsk(ask, { action: "approve", note: "  ok  " });
  assert.deepEqual(result, { ask: { id: "ask_1", status: "rejected" } });
  const approveUrl = requests[0].url;
  assert.equal(approveUrl, "/api/pending-asks/ask%2F1/answer");
  assert.equal(requests[0].nodeId, "node-a");
  assert.equal(requests[0].init.method, "POST");
  assert.deepEqual(JSON.parse(requests[0].init.body), {
    root_id: "root-1",
    action: "approve",
    answers: {},
    note: "ok",
  });

  await service.answerGlobalPendingAsk(ask, { action: "reject", note: "   " });
  await service.answerGlobalPendingAsk({...ask,task_id:"task-1",kind:"question",source:"router"},{action:"answer",answers:{q_0:"yes"}});
  assert.equal(requests[2].url,"/api/tasks/task-1/pending-asks/ask%2F1/answer");
  assert.equal(requests[2].nodeId,"node-a");
  const rejectBody = JSON.parse(requests[1].init.body);
  assert.equal(rejectBody.action, "reject");
  assert.equal("note" in rejectBody, false, "empty note must be omitted like task endpoint");
  assert.equal(rejectBody.root_id, "root-1");
});

test("pending ask bucket merge keeps failed nodes, replaces successes, drops removed nodes", async () => {
  const model = loadModule("src/shared/pendingAskTypes.ts", [
    "collectPendingAskTargets",
    "mergePendingAskBuckets",
    "flattenPendingAsks",
    "selectSessionPendingAsks",
    "isPendingAskRefreshEvent",
  ]);
  const staleA = [{ id: "ask-a", source: "action_gate", kind: "approval" }];
  const staleB = [{ id: "ask-b", source: "action_gate", kind: "approval" }];
  const prev = {
    a: { nodeName: "A", asks: staleA },
    b: { nodeName: "B", asks: staleB },
    removed: { asks: [{ id: "ask-old" }] },
  };
  const next = model.mergePendingAskBuckets(prev, [
    { nodeId: "a", nodeName: "A", ok: false, asks: [], error: "offline" },
    { nodeId: "b", nodeName: "B", ok: true, asks: [{ id: "ask-b2" }] },
    { nodeId: "c", nodeName: "C", ok: true, asks: [{ id: "ask-c" }] },
  ]);
  assert.equal(next.a.asks, staleA, "failed node keeps its previous snapshot");
  assert.deepEqual(next.b.asks, [{ id: "ask-b2" }], "successful node replaces its bucket");
  assert.deepEqual(next.c.asks, [{ id: "ask-c" }], "new node is added");
  assert.equal("removed" in next, false, "nodes no longer present are dropped");
  assert.deepEqual(plain(model.flattenPendingAsks(next).map((ask) => ask.id)), ["ask-a", "ask-b2", "ask-c"]);

  assert.deepEqual(plain(model.collectPendingAskTargets([], "self")), [{ id: "self" }], "empty nodes fall back to active node");
  assert.deepEqual(
    plain(model.collectPendingAskTargets([{ id: "a", name: "A" }, { id: "a", name: "dup" }, { id: "" }])),
    [{ id: "a", name: "A" }],
    "targets dedupe by node id",
  );
  assert.equal(model.isPendingAskRefreshEvent("pending_asks.changed"), true);
  assert.equal(model.isPendingAskRefreshEvent("ws.reconnected"), true);
  assert.equal(model.isPendingAskRefreshEvent("task.updated"), true);
});

test("session approvals show only approvals bound to the current session and node", async () => {
  const { selectSessionPendingAsks } = loadModule("src/shared/pendingAskTypes.ts", ["selectSessionPendingAsks"]);
  const asks = [
    { id: "mine", source: "action_gate", kind: "approval", session_key: "sess-1", root_id: "root-1", _nodeId: "node-a" },
    { id: "other-session", source: "action_gate", kind: "approval", session_key: "sess-2", root_id: "root-1", _nodeId: "node-a" },
    { id: "other-node", source: "action_gate", kind: "approval", session_key: "sess-1", root_id: "root-1", _nodeId: "node-b" },
    { id: "taskless-question", source: "router", kind: "question", session_key: "sess-1", root_id: "root-1", _nodeId: "node-a" },
    { id: "scoped", source: "action_gate", kind: "approval", session_key: "sess-3", root_id: "root-1", _nodeId: "node-a" },
  ];
  assert.deepEqual(
    plain(selectSessionPendingAsks(asks, { sessionKey: "sess-1", rootId: "root-1", nodeId: "node-a" }).map((a) => a.id)),
    ["mine"],
  );
  assert.deepEqual(
    plain(selectSessionPendingAsks(asks, { sessionKey: "node-a::root-1::sess-3", rootId: "root-1", nodeId: "node-a" }).map((a) => a.id)),
    ["scoped"],
    "scoped session keys still match raw session_key",
  );
});

test("unified AskCard renders approve/reject with i18n and note field", async () => {
  const { I18nProvider } = await import("../src/i18n/index.tsx");
  const { AskCard } = await import("../src/components/ask/AskCard.tsx");
  const html = renderToString(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(AskCard, {
        ask: { id: "ask-1", source: "action_gate", kind: "approval", action_summary: "删除会话", action_reason: "不可恢复" },
        testIdPrefix: "global-pending-ask",
        onAnswer: async () => {},
      }),
    ),
  );
  assert.match(html, /global-pending-ask-card/);
  assert.match(html, /global-pending-ask-note/);
  assert.match(html, /global-pending-ask-approve/);
  assert.match(html, /global-pending-ask-reject/);
  assert.match(html, /删除会话/);
  assert.match(html, /不可恢复/);
  const source = read("src/components/ask/AskCard.tsx");
  assert.match(html, /ask-user-state/);
  assert.equal(html.match(/type="radio"/g)?.length, 2);
  assert.match(source, /\bt\(/, "card text must use i18n");
});

test("global and session approval surfaces refresh per node and legacy approval UI is gone", () => {
  const hook = read("src/hooks/usePendingAsksStore.ts");
  assert.match(hook, /const nodes = getNodes\(\);[\s\S]*collectPendingAskTargets\(nodes,/);
  assert.match(hook, /fetchPendingAsksByNode/);
  assert.match(hook, /void refresh\(\)/, "initial load must refresh");
  assert.match(hook, /"pending_asks\.changed"/);
  assert.match(hook, /"ws\.reconnected"/);
  assert.match(hook, /subscribeEvents/);
  assert.match(hook, /mergePendingAskBuckets/);

  const center = read("src/components/ask/GlobalPendingAskCenter.tsx");
  assert.match(center, /createPortal\(/);
  assert.match(center, /AskCard/);
  assert.match(center, /answerAsk\(/);
  assert.match(center, /global-pending-asks/);

  const session = read("src/components/session/SessionPendingApprovals.tsx");
  assert.match(session, /selectSessionPendingAsks/);
  assert.match(session, /AskCard/);
  assert.match(session, /answerAsk\(/);

  const appRoot = read("src/app/AppRootView.tsx");
  assert.match(appRoot, /PendingAsksProvider/);
  assert.match(read("src/components/action/ComposerTopChips.tsx"), /<GlobalPendingAskCenter\s*\/>/);
  const viewer = read("src/components/session/SessionViewer.tsx");
  assert.match(viewer, /SessionPendingApprovals/);

  for (const gone of [
    "src/services/approvals/approvalApi.ts",
    "src/services/approvals/approvalStore.ts",
    "src/components/session/ActionApprovalCard.tsx",
    "src/components/session/actionApprovalCardView.ts",
    "src/shared/approvalTypes.ts",
    "src/app/realtimeWsApprovalHandlers.ts",
  ]) {
    assert.equal(fs.existsSync(path.join(root, gone)), false, `${gone} must be removed`);
  }
  const legacy = read("src/components/session/SessionViewerTimeline.tsx");
  assert.doesNotMatch(legacy, /ActionApprovalCard|approvalFromMeta|decideApproval|\/api\/approvals/);
  const allSource = [
    "src/services/pendingAsks.ts",
    "src/components/ask/GlobalPendingAskCenter.tsx",
    "src/components/session/SessionPendingApprovals.tsx",
    "src/components/task/TaskPendingAskCard.tsx",
    "src/components/session/SessionViewerTimeline.tsx",
  ].map(read).join("\n");
  assert.doesNotMatch(allSource, /\/api\/approvals|approval\.created|approval\.updated/);
});

test("approval panel anchors to trigger and exposes the original task", () => {
  const panel = read("src/components/ask/GlobalPendingAskCenter.tsx");
  assert.match(panel, /<Source [^>]+\/>\s*<AskCard ask=/);
  assert.doesNotMatch(panel, /embedded/);
  assert.ok(panel.includes("getBoundingClientRect()"));
  assert.ok(panel.includes("openTask(ask)"));
  assert.ok(panel.includes("projectName"));
  const zh = read("src/i18n/locales/zh-CN-tasks.ts");
  for (const label of ["待审批 ({count})", "全局审批", "查看任务"]) assert.ok(zh.includes(label));
});
