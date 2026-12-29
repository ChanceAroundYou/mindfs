import { expect, test } from "vitest";
import { finishWorktreeMessage } from "../src/shared/finishWorktreeMessage";

const t = (key: string, params?: { files?: string }) => params ? `${key}:${params.files}` : key;

test("finish notifications distinguish teardown, waiting and agent start", () => {
  expect(finishWorktreeMessage({ action: "teardown" }, t)).toBeNull();
  expect(finishWorktreeMessage({ action: "session_running" }, t)).toBe("task.finishWorktreeSessionRunning");
  expect(finishWorktreeMessage({ action: "finish_turn_started", plan: { mechanical: false, reason: "dirty", files: ["a", "b"] } }, t))
    .toBe("task.finishWorktreeStarted — task.finishWorktreePlanFiles:a, b — dirty");
});
