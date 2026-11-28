import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "vitest";

const read = (relative) => fs.readFileSync(path.resolve(import.meta.dirname, "../src", relative), "utf8");
const hook = read("components/session/useSessionChildTree.ts");

test("shared child-tree hook owns the common tree state machine", () => {
  for (const state of ["expandedChildren", "loadingChildren", "childrenHasMore"]) {
    assert.match(hook, new RegExp(`const \\[${state}, set`), `${state} must be owned by the shared hook`);
  }
  assert.match(hook, /parseForkSessionSource\(item\.source\)/, "fork sessions remain top-level");
  assert.match(
    hook,
    /useState<Record<string, boolean>>\(\{\}\)/,
    "child expansion starts empty — sub-sessions default collapsed (2026-11-28)",
  );
  assert.doesNotMatch(hook, /slice\(0, COLLAPSED_CHILD_SESSION_LIMIT\)/, "no default three-child preview");
  assert.match(hook, /const toggleChild = async/, "pagination and expansion transition stay together");
});

test("collapsed sub-sessions keep only the selected/running chain", () => {
  assert.match(hook, /function isRunningSession/, "running predicate must exist");
  assert.match(hook, /item\.pending === true/);
  assert.match(hook, /item\.presence === "running"/);
  assert.match(hook, /item\.presence === "awaiting"/);
  assert.match(
    hook,
    /for \(const item of items\) \{\s*if \(!isRunningSession\(item\)\) continue;\s*activeParents\.add\(item\.key\)/,
    "running sessions and their ancestor chain must join activeParents",
  );
  assert.match(
    hook,
    /visible = active \? \(expanded \? children : collapsedChildSessions\(children, activeParents\)\) : \[\]/,
    "collapsed view only shows the selected/running chain",
  );
  assert.match(
    hook,
    /function collapsedChildSessions[\s\S]*children\.filter\(\(child\) => activeParents\.has\(child\.key\)\)/,
    "collapsed helper filters by the active chain instead of taking the first N",
  );
  assert.match(
    hook,
    /children\.length > 0 && !!selectedKey && scopeMatches && item\.key === selectedKey/,
    "the toggle only attaches to the selected parent session",
  );
});

test("child expansion resets when the selected session changes", () => {
  assert.match(
    hook,
    /if \(selectionRef\.current !== selectionId\)[\s\S]*setExpandedChildren\(\{\}\)/,
    "switching the selected session clears expansion state",
  );
  const multi = read("components/session/useMultiProjectSessionList.ts");
  assert.doesNotMatch(multi, /initialExpandedChildren/, "multi-project no longer seeds expansion from storage");
  assert.doesNotMatch(multi, /EXPANDED_CHILDREN_STORAGE_KEY/, "child expansion is not persisted");
  assert.doesNotMatch(multi, /sessionPanelExpandedChildren/, "no localStorage key for child expansion");
});

test("both sidebar paths delegate child trees to the shared hook", () => {
  const single = read("components/session/SessionList.tsx");
  const multi = read("components/session/useMultiProjectSessionList.ts");
  assert.match(single, /useSessionChildTree\(/);
  assert.match(multi, /useSessionChildTree\(/);
  assert.match(multi, /selectedScope: \{ rootId: selectedRootId, nodeId: selectedNodeId \}/, "multi-project selection remains node-scoped");
});