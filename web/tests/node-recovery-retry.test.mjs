import assert from "node:assert/strict";
import { afterEach, beforeEach, test, vi } from "vitest";
import { NodeRetryTimer, recoveryRetryDelay } from "../src/services/net/nodeRetry.ts";

beforeEach(() => {
  vi.useFakeTimers();
});

afterEach(() => {
  vi.useRealTimers();
});

test("失败后按退避节奏自动重试，上限 40s", () => {
  assert.deepEqual(
    [0, 1, 2, 3, 4, 9].map((n) => recoveryRetryDelay(n)),
    [5000, 10000, 20000, 40000, 40000, 40000],
  );
});

test("每次失败后重新排期，到点才执行", () => {
  const timer = new NodeRetryTimer();
  const runs = [];
  timer.schedule(() => runs.push("a"));
  vi.advanceTimersByTime(4999);
  assert.deepEqual(runs, []);
  vi.advanceTimersByTime(1);
  assert.deepEqual(runs, ["a"]);

  timer.schedule(() => runs.push("b"));
  vi.advanceTimersByTime(9999);
  assert.deepEqual(runs, ["a"], "第二次重试必须退避到 10s 之后");
  vi.advanceTimersByTime(1);
  assert.deepEqual(runs, ["a", "b"]);
});

test("恢复后 reset 让下一次失败重新从 5s 起步", () => {
  const timer = new NodeRetryTimer();
  const runs = [];
  timer.schedule(() => runs.push(1));
  timer.schedule(() => runs.push(2));
  timer.reset();

  timer.schedule(() => runs.push(3));
  vi.advanceTimersByTime(5000);
  assert.deepEqual(runs, [3]);
});

test("clear 取消未执行的重试", () => {
  const timer = new NodeRetryTimer();
  const runs = [];
  timer.schedule(() => runs.push("x"));
  timer.clear();
  vi.advanceTimersByTime(60000);
  assert.deepEqual(runs, []);
});