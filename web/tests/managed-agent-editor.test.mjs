import { test } from "vitest";
import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";

const component = readFileSync(new URL("../src/components/file/AgentConfigSyncStatus.tsx", import.meta.url), "utf8");
const hook = readFileSync(new URL("../src/components/file/useManagedAgentFiles.ts", import.meta.url), "utf8");
const service = readFileSync(new URL("../src/services/agent/managedAgents.ts", import.meta.url), "utf8");

test("shared agent editor uses controller paths and a guarded hook", () => {
  assert.match(hook, /fetchManagedAgentFiles/);
  assert.match(hook, /saveManagedAgentFile/);
  assert.match(service, /controlPath\("\/api\/control-plane\/agents/);
  assert.match(service, /X-MindFS-Local/);
  assert.match(component, /listing\.can_edit/);
  assert.match(component, /listing\.ready/);
  assert.match(component, /managedFilesSearch/);
  assert.match(component, /managedDevices/);
  assert.match(component, /Save and sync|managedSave/);
  assert.doesNotMatch(component, /from ["'][^"']*services\//);
});
