import { expect, test, vi } from "vitest";
import { createBranchRequests } from "../src/shared/branchRequests";
import type { GitBranchesPayload } from "../src/services/git";

function deferred() {
  let resolve!: (payload: GitBranchesPayload) => void;
  let reject!: (error: unknown) => void;
  const promise = new Promise<GitBranchesPayload>((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}

test("only the latest node and root request can change branch state", async () => {
  const first = deferred(), second = deferred();
  const fetch = vi.fn().mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);
  const requests = createBranchRequests(fetch);
  const setters = { branches: vi.fn(), loading: vi.fn(), error: vi.fn() };
  const a = requests.load("same", "node-a", setters, "failed");
  const b = requests.load("same", "node-b", setters, "failed");
  second.resolve({ branches: [] }); await b;
  first.reject(new Error("old failure")); await a;
  expect(fetch.mock.calls).toEqual([["same", "node-a"], ["same", "node-b"]]);
  expect(setters.error).not.toHaveBeenCalledWith("old failure");
  expect(setters.loading.mock.calls.filter(([value]) => !value)).toHaveLength(1);
});

test("invalidating a closed picker prevents its request from updating state", async () => {
  const pending = deferred();
  const requests = createBranchRequests(() => pending.promise);
  const setters = { branches: vi.fn(), loading: vi.fn(), error: vi.fn() };
  const loading = requests.load("project", "node", setters, "failed");
  requests.invalidate();
  pending.resolve({ branches: [] }); await loading;
  expect(setters.branches).toHaveBeenCalledTimes(1);
  expect(setters.loading).not.toHaveBeenCalledWith(false);
});
