import assert from "node:assert/strict";
import { test } from "vitest";
import { mergeWorkDirIntoState } from "../src/hooks/sessionWorktreeWorkDir.ts";

// 外部 repoint（另一个客户端 / 看板）只会经 WS session.meta.updated 推进 work_dir。
// 面板必须先把新值合并进当前快照，再整份重拉；这里钉合并逻辑本身。
test("mergeWorkDirIntoState 用新的 work_dir 覆盖旧 runtime_root_path", () => {
  const state = {
    runtime_root_path: "/repo/.worktree/old",
    main_checkout: "/repo",
    cwd_is_worktree: true,
    cwd_branch: "old",
  };
  const merged = mergeWorkDirIntoState(state, "/repo/.worktree/new");
  assert.equal(merged.runtime_root_path, "/repo/.worktree/new");
  assert.equal(merged.cwd_is_worktree, true);
  assert.equal(merged.cwd_branch, "old", "分支要等重拉结果，不能凭路径猜");
});

test("mergeWorkDirIntoState 把空 work_dir 落回主 checkout", () => {
  const state = {
    runtime_root_path: "/repo/.worktree/old",
    main_checkout: "/repo",
    cwd_is_worktree: true,
    cwd_branch: "old",
  };
  const merged = mergeWorkDirIntoState(state, "");
  // 与服务端 session.RuntimeRootPath 同口径：空串 = 主 checkout，展示层再回落到 main_checkout。
  assert.equal(merged.runtime_root_path, "");
  assert.equal(merged.cwd_is_worktree, false);
  assert.equal(merged.cwd_branch, undefined);
});

test("mergeWorkDirIntoState 原值不变时保持同一引用", () => {
  const state = { runtime_root_path: "", main_checkout: "/repo", cwd_is_worktree: false };
  assert.equal(mergeWorkDirIntoState(state, ""), state);
  assert.equal(mergeWorkDirIntoState(null, "/repo"), null);
});