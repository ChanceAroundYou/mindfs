import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

test("send-shortcut", async () => {
const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
const actionBar = readFileSync(new URL("../src/components/action/ActionBar.tsx", import.meta.url), "utf8");
const actionBarHandlers = readFileSync(new URL("../src/components/action/useActionBarHandlers.ts", import.meta.url), "utf8");
const settingsPage = readFileSync(new URL("../src/components/settings/SettingsPage.tsx", import.meta.url), "utf8");
const overlays = readFileSync(new URL("../src/components/file/FileTreeHeaderOverlays.tsx", import.meta.url), "utf8");
const shortcutService = readFileSync(new URL("../src/services/sendShortcut.ts", import.meta.url), "utf8");
const shortcutShared = readFileSync(new URL("../src/shared/sendShortcut.ts", import.meta.url), "utf8");
const shortcutPopover = readFileSync(new URL("../src/components/file/FileTreeSendShortcutPopover.tsx", import.meta.url), "utf8");

assert.match(
  app,
  /useState<SendShortcut \| null>\(loadSendShortcut\)[\s\S]*?persistSendShortcut\(sendShortcut\)/,
  "the selected send shortcut should survive app reloads",
);
assert.match(
  settingsPage,
  /t\("fileTree\.sendShortcut"\)[\s\S]*?<FileTreeSendShortcutPopover[\s\S]*?embedded/,
  "the settings page should render the shortcut editor in place",
);
assert.doesNotMatch(
  settingsPage,
  /onClose\(\);\s*openSendShortcut\(\)/,
  "the shortcut row must not close the settings page and reopen the sidebar popover",
);
assert.doesNotMatch(
  overlays,
  /<FileTreeSendShortcutPopover/,
  "the sidebar overlays no longer host a floating shortcut popover",
);
assert.doesNotMatch(shortcutPopover, /t\("common\.cancel"\)/, "the shortcut editor should not render a cancel button");
assert.match(
  shortcutPopover,
  /if \(embedded\) return[\s\S]*?position: "absolute"/,
  "the embedded editor renders inline while the floating variant keeps its anchor styles",
);
assert.ok(
  settingsPage.indexOf('t("fileTree.sendShortcut")') > settingsPage.indexOf('t("fileTree.enterKeySend")'),
  "the send shortcut editor should follow the enter-key toggle in the files section",
);
assert.match(
  shortcutShared,
  /shortcut\.alt \|\| shortcut\.ctrl \|\| shortcut\.meta/,
  "send shortcuts should require a non-Shift modifier to avoid firing while typing",
);
assert.match(shortcutService, /formatSendShortcut[\s\S]*shared\/sendShortcut/);
assert.match(
  actionBarHandlers,
  /e\.key !== "Enter"[\s\S]*?matchesSendShortcut\(e\.nativeEvent, normalizedSendShortcut\)[\s\S]*?void handleSend\(\)/,
  "non-Enter shortcuts should send from the message editor",
);
assert.match(
  actionBarHandlers,
  /matchesSendShortcut\(event, normalizedSendShortcut\)[\s\S]*?void handleSend\(\)[\s\S]*?if \(event\?\.shiftKey\)/,
  "Enter-based shortcuts should be handled once and before the newline behavior",
);
});
