// workflow run graph PUT 的契约测试：
//   1. 冲突解析是纯函数，直接在 node 环境 import 验证（数字/字符串/缺失）。
//   2. 请求形状（PUT + {revision, graph} + root_id/node_id 透传）按仓库惯例
//      用 source contract 钉住——service 层 import net/api，起真实 fetch 在
//      node 环境脆弱，同 workflow-agent-authoring-service.test.mjs 的做法。
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "vitest";
import { workflowRunEditConflictRevision } from "../src/services/task/runView.ts";

const root = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

test("conflict revision parses numbers, numeric strings, and absent payloads", () => {
  assert.equal(workflowRunEditConflictRevision({ payload: { current_revision: 7 } }), 7);
  assert.equal(workflowRunEditConflictRevision({ payload: { current_revision: "7" } }), 7);
  assert.equal(workflowRunEditConflictRevision({ payload: { current_revision: "" } }), undefined);
  assert.equal(workflowRunEditConflictRevision({ payload: { current_revision: "abc" } }), undefined);
  assert.equal(workflowRunEditConflictRevision({ payload: {} }), undefined);
  assert.equal(workflowRunEditConflictRevision(new Error("boom")), undefined);
  assert.equal(workflowRunEditConflictRevision(undefined), undefined);
});

test("putWorkflowRunGraph sends PUT {revision, graph} to the workflow-run route", () => {
  const src = read("src/services/task/runView.ts");
  assert.match(src, /export\s+async\s+function\s+putWorkflowRunGraph\s*\(/);
  assert.match(src, /method:\s*"PUT"/);
  assert.match(src, /\/api\/tasks\/\$\{encodeURIComponent\(taskId\)\}\/workflow-run/);
  assert.match(src, /appURL\(/);
  // body 走服务端契约：{revision, graph}（整数 revision + 完整 WorkflowDefinition）。
  assert.match(src, /JSON\.stringify\(\{\s*revision,\s*graph\s*\}\)/);
  assert.match(src, /root_id/);
  // 节点 id 透传（多节点路由），与 fetchWorkflowRun 同模式。
  assert.match(src, /appURL\(`[^`]*workflow-run`,\s*params,\s*nodeId\)/);
});

test("409 becomes a conflict error carrying current_revision when present", () => {
  const src = read("src/services/task/runView.ts");
  assert.match(src, /WorkflowRunEditConflictError/);
  assert.match(src, /status\s*===?\s*409/);
  assert.match(src, /current_revision/);
  // 冲突时抛出带 current_revision 的错误；缺失时 hook 回退到重新拉取。
  assert.match(src, /throw\s+new\s+WorkflowRunEditConflictError/);
});
