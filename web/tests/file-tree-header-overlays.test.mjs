import { test } from "vitest";
import assert from "node:assert/strict";
import { rawReadFileSync } from "./source-map.mjs";

const read = (path) => rawReadFileSync(new URL(path, import.meta.url), "utf8");

test("FileTree delegates its header menu and overlay presentation as one view module", () => {
  const tree = read("../src/components/file/FileTree.tsx");
  const overlays = read("../src/components/file/FileTreeHeaderOverlays.tsx");
  const agentConfigOverlay = read("../src/components/file/FileTreeAgentConfigOverlay.tsx");
  const settings = read("../src/components/settings/SettingsPage.tsx");

  assert.match(tree, /<FileTreeHeaderOverlays[\s\S]*ctx=\{\{/);
  assert.doesNotMatch(tree, /<FileTreeSettingsMenu|<AgentConfigPopover|<FileTreeSessionNamingPopover/);
  assert.match(overlays, /<FileTreeSettingsMenu/);
  assert.doesNotMatch(overlays, /<AgentLifecyclePopover|<NodeManagerPanel/);
  assert.match(overlays, /agentConfigFlow && !settingsOpen \? <FileTreeAgentConfigOverlay/);
  assert.match(agentConfigOverlay, /<AgentConfigPopover/);
  assert.match(settings, /<AgentSettingsSection/);
  assert.match(settings, /<NodeManagerPanel[\s\S]*embedded/);
  assert.match(settings, /<FileTreeSessionNamingPopover/);
});
