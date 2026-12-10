// runFrozen 的纯函数测试：客户端镜像服务端的冻结口径，但服务端仍是权威。
// 冻结规则（与 kanban.WorkflowRun.FrozenNodeIDs + workflowRunFrozenNodes 对齐）：
//   1. run.node_states[id] 存在、非空且不是 "pending" → 冻结；
//   2. 本轮每条 NodeRun 的 node_id 冻结，loop_path（Loop 容器 id）冻结；
//   3. Loop 容器被冻结 → 它内部的所有节点只读（嵌套 Loop 递归）。
// 未触发的节点（含尚未迭代的 Loop 内部节点）保持可编辑——这是本功能的核心。
import assert from "node:assert/strict";
import { test } from "vitest";
import {
  isWorkflowRunNodeFrozen,
  workflowRunFrozenNodeIDs,
} from "../src/components/task/workflowAuthoring/runFrozen.ts";
import type { WorkflowRunPayload } from "../src/shared/taskComments.ts";

function runFixture(overrides: Partial<WorkflowRunPayload> = {}): WorkflowRunPayload {
  return {
    id: "run-1",
    task_id: "task-1",
    revision: 4,
    graph: {
      nodes: [
        { id: "plan", kind: "agent", params: { prompt: "plan" } },
        { id: "gate", kind: "human_gate", params: {} },
        { id: "note", kind: "notify", params: { message: "done" } },
        {
          id: "loop",
          kind: "loop",
          params: {
            graph: {
              nodes: [
                { id: "inner-a", kind: "agent", params: {} },
                { id: "inner-b", kind: "condition", params: {} },
              ],
              edges: [],
            },
          },
        },
      ],
      edges: [
        { from: "plan", to: "gate" },
        { from: "gate", to: "note" },
        { from: "note", to: "loop" },
      ],
    },
    node_states: {},
    ...overrides,
  };
}

test("frozen follows node_states: pending and empty stay editable", () => {
  const run = runFixture({ node_states: { plan: "done", gate: "pending", note: "" } });
  const frozen = workflowRunFrozenNodeIDs(run, []);
  assert.deepEqual([...frozen], ["plan"]);
});

test("non-pending failure and running states are frozen too", () => {
  const run = runFixture({ node_states: { plan: "failed", gate: "running" } });
  const frozen = workflowRunFrozenNodeIDs(run, []);
  assert.deepEqual([...frozen].sort(), ["gate", "plan"]);
});

test("every run marker node_id and loop_path is frozen", () => {
  const run = runFixture();
  const frozen = workflowRunFrozenNodeIDs(run, [
    { node_id: "gate" },
    { node_id: "inner-a", loop_path: "loop" },
  ]);
  assert.ok(frozen.has("gate"));
  assert.ok(frozen.has("inner-a"));
  assert.ok(frozen.has("loop"));
  // 未提到的节点不受 marker 影响
  assert.ok(!frozen.has("plan"));
  assert.ok(!frozen.has("note"));
});

test("empty markers and null runs fall back to node_states only", () => {
  const run = runFixture({ node_states: { plan: "done" } });
  assert.deepEqual([...workflowRunFrozenNodeIDs(run, null)], ["plan"]);
  assert.deepEqual([...workflowRunFrozenNodeIDs(run, [])], ["plan"]);
});

test("a frozen loop container freezes all inner nodes", () => {
  const run = runFixture({ node_states: { loop: "running" } });
  const frozen = workflowRunFrozenNodeIDs(run, []);
  assert.ok(frozen.has("loop"));
  assert.ok(frozen.has("inner-a"));
  assert.ok(frozen.has("inner-b"));
});

test("loop_path marker freezing the container freezes its interior as well", () => {
  const run = runFixture();
  const frozen = workflowRunFrozenNodeIDs(run, [{ loop_path: "loop" }]);
  assert.ok(frozen.has("loop"));
  assert.ok(frozen.has("inner-a"));
  assert.ok(frozen.has("inner-b"));
});

test("untriggered loop and its inner nodes stay editable", () => {
  // 用户目标：还没迭代过的 Loop 内部节点必须可编辑。
  const run = runFixture({ node_states: { plan: "done" } });
  const frozen = workflowRunFrozenNodeIDs(run, [{ node_id: "plan" }]);
  assert.ok(!frozen.has("loop"));
  assert.ok(!frozen.has("inner-a"));
  assert.ok(!frozen.has("inner-b"));
  assert.ok(!frozen.has("gate"));
  assert.ok(!frozen.has("note"));
});

test("nested loops inside a frozen loop freeze recursively", () => {
  const run = runFixture({
    node_states: { outer: "done" },
    graph: {
      nodes: [
        {
          id: "outer",
          kind: "loop",
          params: {
            graph: {
              nodes: [
                {
                  id: "mid",
                  kind: "loop",
                  params: { graph: { nodes: [{ id: "deep", kind: "agent", params: {} }], edges: [] } },
                },
              ],
              edges: [],
            },
          },
        },
      ],
      edges: [],
    },
  });
  const frozen = workflowRunFrozenNodeIDs(run, []);
  assert.ok(frozen.has("outer"));
  assert.ok(frozen.has("mid"));
  assert.ok(frozen.has("deep"));
});

test("a loop without an inner graph freezes nothing extra", () => {
  const run = runFixture({ node_states: { loop: "done" }, graph: { nodes: [{ id: "loop", kind: "loop", params: {} }], edges: [] } });
  const frozen = workflowRunFrozenNodeIDs(run, []);
  assert.deepEqual([...frozen], ["loop"]);
});

test("helper: frozen parent loop makes inner nodes read-only", () => {
  const frozen = new Set(["loop"]);
  assert.ok(isWorkflowRunNodeFrozen(frozen, "inner-a", "loop"));
  assert.ok(isWorkflowRunNodeFrozen(frozen, "loop"));
  assert.ok(isWorkflowRunNodeFrozen(frozen, undefined, "loop"));
  assert.ok(!isWorkflowRunNodeFrozen(frozen, "plan", "other"));
  assert.ok(!isWorkflowRunNodeFrozen(frozen, "plan"));
  assert.ok(!isWorkflowRunNodeFrozen(new Set(), "plan", "loop"));
});