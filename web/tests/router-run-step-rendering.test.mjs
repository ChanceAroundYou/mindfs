// Dependency-free contract for the additive router Step projection in the run timeline.
// Runs with `node --test` (no vitest / React / node_modules needed).
import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";
import { routerStepLabel, routerStepsForTurn } from "../src/shared/taskComments.ts";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const read = (rel) => readFileSync(path.join(root, rel), "utf8");

const steps = [
  { step_id: "s-2", turn_id: "turn-a", kind: "reply", seq: 2, event_ids: ["evt-r1"] },
  { step_id: "s-1", turn_id: "turn-a", kind: "tool", seq: 1, event_ids: ["evt-t1", "evt-t2"] },
  { step_id: "s-3", turn_id: "turn-b", kind: "gate", seq: 3, event_ids: ["evt-g1"] },
  { step_id: "s-4", turn_id: "turn-a", kind: "file", seq: 4, event_ids: [] },
];

test("steps are additive and group under their own Agent Turn in wire order", () => {
  const turnA = routerStepsForTurn(steps, "turn-a");
  assert.deepEqual(
    turnA.map((step) => [step.step_id, step.kind, step.seq]),
    [["s-2", "reply", 2], ["s-1", "tool", 1], ["s-4", "file", 4]],
  );
  assert.deepEqual(turnA[1].event_ids, ["evt-t1", "evt-t2"]);
  assert.deepEqual(routerStepsForTurn(steps, "turn-b").map((step) => step.step_id), ["s-3"]);
  assert.deepEqual(routerStepsForTurn(steps, "turn-missing"), []);
  assert.deepEqual(steps, [
    { step_id: "s-2", turn_id: "turn-a", kind: "reply", seq: 2, event_ids: ["evt-r1"] },
    { step_id: "s-1", turn_id: "turn-a", kind: "tool", seq: 1, event_ids: ["evt-t1", "evt-t2"] },
    { step_id: "s-3", turn_id: "turn-b", kind: "gate", seq: 3, event_ids: ["evt-g1"] },
    { step_id: "s-4", turn_id: "turn-a", kind: "file", seq: 4, event_ids: [] },
  ]);
});

test("old trajectories without steps, with null steps, or with malformed entries keep rendering", () => {
  for (const legacy of [undefined, null, {}, "no-steps", 42]) {
    assert.deepEqual(routerStepsForTurn(legacy, "turn-a"), []);
  }
  assert.deepEqual(
    routerStepsForTurn(
      [null, "junk", { step_id: "", turn_id: "turn-a" }, { step_id: "s-5", turn_id: "turn-b" }],
      "turn-a",
    ),
    [],
  );
});

test("step kinds use the RunTimeline localization keys with a safe fallback", () => {
  const shared = read("src/shared/taskComments.ts");
  assert.match(shared, /task\.runTimeline\.step\.tool/);
  assert.match(shared, /task\.runTimeline\.step\.file/);
  assert.match(shared, /task\.runTimeline\.step\.gate/);
  assert.match(shared, /task\.runTimeline\.step\.reply/);
  const en = read("src/i18n/locales/en-US-tasks.ts");
  const zh = read("src/i18n/locales/zh-CN-tasks.ts");
  for (const kind of ["tool", "file", "gate", "reply", "unknown"]) {
    assert.match(en, new RegExp(`task\\.runTimeline\\.step\\.${kind}`));
    assert.match(zh, new RegExp(`task\\.runTimeline\\.step\\.${kind}`));
  }
  assert.equal(routerStepLabel("tool", (key) => key), "task.runTimeline.step.tool");
  assert.equal(routerStepLabel("file", (key) => key), "task.runTimeline.step.file");
  assert.equal(routerStepLabel("gate", (key) => key), "task.runTimeline.step.gate");
  assert.equal(routerStepLabel("reply", (key) => key), "task.runTimeline.step.reply");
  assert.equal(routerStepLabel("unknown", (key) => key), "task.runTimeline.step.unknown");
  assert.equal(routerStepLabel(null, (key) => key), "task.runTimeline.step.unknown");
});

test("run history still forwards the whole trajectory to the timeline", () => {
  const model = read("src/components/task/runTimelineModel.ts");
  const entry = read("src/components/task/RunViewEntry.tsx");
  assert.match(model, /trajectory: run\.trajectory/);
  assert.match(entry, /trajectory=\{group\.trajectory\}/);
});

test("RunTimeline nests labeled Step rows under each Agent Turn and collapses raw event IDs", () => {
  const shared = read("src/shared/taskComments.ts");
  const timeline = read("src/components/task/RunTimeline.tsx");
  assert.match(shared, /steps\?:\s*RouterStepPayload\[\]/);
  assert.match(shared, /step_id:\s*string/);
  assert.match(shared, /event_ids:\s*string\[\]/);

  // Both the segment-nested and the standalone Turn lists use the same Step grouping.
  const groupedTurns = timeline.match(/steps=\{routerStepsForTurn\(trajectory\?\.steps, turn\.id\)\}\s+t=\{t\}/g) ?? [];
  assert.equal(groupedTurns.length, 2, "each Agent Turn render site must pass its own steps");
  assert.match(timeline, /data-testid=\{`agent-turn-steps-\$\{turn\.id\}`\}/);
  assert.match(timeline, /routerStepLabel\(step\.kind,\s*t\)/);
  assert.match(timeline, /agent-step-\$\{(?:turnId|turn\.id)\}-\$\{step\.step_id\}/);
  assert.match(timeline, /agent-step-events-\$\{(?:turnId|turn\.id)\}-\$\{step\.step_id\}/);

  const stepRow = timeline.slice(timeline.indexOf("function AgentStepRow"));
  const summary = stepRow.slice(stepRow.indexOf("<summary"), stepRow.indexOf("</summary>"));
  assert.match(summary, /Events \(/);
  assert.doesNotMatch(summary, /event_ids/, "raw event IDs must stay inside the collapsed diagnostic list");
  assert.match(stepRow, /(?:step\.event_ids|eventIDs)\.map\(/);

  // Existing Tool/File/Gate/Reply-free projection rows are still present.
  assert.match(timeline, /data-testid="run-trajectory"/);
  assert.match(timeline, /data-testid=\{`agent-turn-\$\{turn\.id\}`\}/);
  assert.match(timeline, /data-testid=\{`agent-turn-events-\$\{turn\.id\}`\}/);
});
