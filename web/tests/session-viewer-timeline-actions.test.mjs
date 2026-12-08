import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

test("session-viewer-timeline-actions", async () => {
const root = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");
const view = read("src/components/session/SessionViewerTimeline.tsx");
const hook = read("src/components/session/useSessionViewerTimelineActions.ts");

assert.doesNotMatch(view, /services\/(session|prompts|approvals)/);
assert.match(view, /useSessionViewerTimelineActions\(\)/);
assert.match(hook, /import \{ isPersistedSeq \} from "\.\.\/\.\.\/services\/session"/);
assert.match(hook, /import \{ savePrompt \} from "\.\.\/\.\.\/services\/prompts"/);
assert.match(hook, /import \{ decideApproval \} from "\.\.\/\.\.\/services\/approvals\/approvalApi"/);
assert.match(hook, /return \{ isPersistedSeq, savePrompt, decideApproval \}/);

console.log("session viewer timeline actions contract ok");
});
