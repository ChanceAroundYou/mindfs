// run 模式编辑器的保存编排：CAS 成功 / 409 冲突 / 其他错误的行为测试。
// saveRunGraph 是 useWorkflowRunEditor 里抽出来的纯编排（依赖注入），
// 在 node 环境直接驱动，不需要 React 渲染——冲突路径的「保留本地编辑、
// 只刷新 revision/run」是这次改动的核心语义，必须被行为钉住。
import assert from "node:assert/strict";
import { test } from "vitest";
import { saveRunGraph } from "../src/components/task/useWorkflowRunEditor.ts";
import { WorkflowRunEditConflictError } from "../src/services/task/runView.ts";
import type { WorkflowRunPayload } from "../src/shared/taskComments.ts";

function runPayload(revision: number): WorkflowRunPayload {
  return {
    id: "run-1",
    task_id: "task-1",
    revision,
    graph: { nodes: [{ id: "a", kind: "agent", params: {} }], edges: [] },
    node_states: {},
    node_outputs: {},
  };
}

test("CAS 成功：刷新 run 并用服务端图覆盖本地，清冲突", async () => {
  const saved: WorkflowRunPayload[] = [];
  const conflicts: unknown[] = [];
  const errors: string[] = [];
  let refreshes = 0;
  const ok = await saveRunGraph({
    putGraph: async () => {},
    refreshRun: async () => { refreshes += 1; return runPayload(4); },
    onSaved: (payload) => saved.push(payload),
    onConflict: (conflict) => conflicts.push(conflict),
    onError: (message) => errors.push(message),
  });
  assert.equal(ok, true);
  assert.equal(refreshes, 1, "成功后只刷新一次");
  assert.equal(saved.length, 1);
  assert.equal(saved[0].revision, 4);
  assert.equal(conflicts.length, 0);
  assert.equal(errors.length, 0);
});

test("409 冲突：保留本地编辑（不 onSaved），带 current_revision 报冲突，并刷新 revision/run 允许重试", async () => {
  const saved: unknown[] = [];
  const conflicts: Array<{ currentRevision?: number }> = [];
  const errors: string[] = [];
  let refreshes = 0;
  const ok = await saveRunGraph({
    putGraph: async () => { throw new WorkflowRunEditConflictError("stale revision", 7); },
    refreshRun: async () => { refreshes += 1; return runPayload(7); },
    onSaved: (payload) => saved.push(payload),
    onConflict: (conflict) => conflicts.push(conflict),
    onError: (message) => errors.push(message),
  });
  assert.equal(ok, false);
  assert.equal(saved.length, 0, "冲突时不得用服务端图覆盖本地编辑");
  assert.equal(conflicts.length, 1);
  assert.equal(conflicts[0].currentRevision, 7);
  assert.equal(refreshes, 1, "冲突后必须重拉 revision/run，用户才能带着新版本重试");
  assert.equal(errors.length, 0);
});

test("409 且服务端没带 current_revision：冲突仍上报，revision 回退到重新拉取", async () => {
  const conflicts: Array<{ currentRevision?: number }> = [];
  let refreshes = 0;
  const ok = await saveRunGraph({
    putGraph: async () => { throw new WorkflowRunEditConflictError("frozen edit", undefined); },
    refreshRun: async () => { refreshes += 1; return runPayload(9); },
    onSaved: () => {},
    onConflict: (conflict) => conflicts.push(conflict),
    onError: () => {},
  });
  assert.equal(ok, false);
  assert.equal(conflicts.length, 1);
  assert.equal(conflicts[0].currentRevision, undefined);
  assert.equal(refreshes, 1);
});

test("其他错误：上报错误，不刷新（本地编辑与 revision 都保持原样）", async () => {
  const errors: string[] = [];
  const conflicts: unknown[] = [];
  let refreshes = 0;
  const ok = await saveRunGraph({
    putGraph: async () => { throw new Error("network down"); },
    refreshRun: async () => { refreshes += 1; return runPayload(1); },
    onSaved: () => {},
    onConflict: (conflict) => conflicts.push(conflict),
    onError: (message) => errors.push(message),
  });
  assert.equal(ok, false);
  assert.deepEqual(errors, ["network down"]);
  assert.equal(conflicts.length, 0);
  assert.equal(refreshes, 0, "非冲突错误不触发重拉");
});