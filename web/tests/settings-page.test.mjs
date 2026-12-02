import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

test("directory sort lives in the sidebar quick menu while the settings page owns the rest", () => {
  const menu = readFileSync(new URL("../src/components/file/FileTreeSettingsMenu.tsx", import.meta.url), "utf8");
  const page = readFileSync(new URL("../src/components/settings/SettingsPage.tsx", import.meta.url), "utf8");
  const overlays = readFileSync(new URL("../src/components/file/FileTreeHeaderOverlays.tsx", import.meta.url), "utf8");
  const css = readFileSync(new URL("../src/components/settings/SettingsPage.css", import.meta.url), "utf8");

  // 全屏浮层必须让出手机状态栏与底部手势区，否则关闭键按不到。
  assert.match(css, /env\(safe-area-inset-top/, "mobile header must respect the top safe area");
  assert.match(css, /env\(safe-area-inset-bottom/, "mobile content must respect the bottom safe area");
  assert.match(css, /height: 100dvh/, "mobile overlay should use the dynamic viewport height");

  assert.match(menu, /onOpenSettings/, "the quick menu should open the settings page");
  assert.match(menu, /settings\.all/);
  assert.match(menu, /fileTree\.globalSort/, "the quick menu restores the directory sort entry");
  assert.match(menu, /<FileTreeSortOptions/);
  assert.match(menu, /DIRECTORY_SORT_OPTIONS/);
  assert.match(menu, /onSortModeChange/);
  assert.doesNotMatch(menu, /APPEARANCE_OPTIONS|LOCALE_OPTIONS|FileTreeFontSizeMenu|newProjectMetaLocation|gitDiffSideBySide/);
  assert.doesNotMatch(menu, /settings\.quick|settings\.appearance/, "theme and language quick switches are removed");

  assert.match(page, /createPortal\([\s\S]*document\.body/);
  assert.match(page, /role="dialog"/);
  assert.match(page, /aria-modal="true"/);
  assert.match(page, /event\.key !== "Escape"/);
  assert.match(page, /settings\.filesInput/);
  assert.match(page, /FONT_SIZE_ROWS\.map/);
  assert.doesNotMatch(page, /DIRECTORY_SORT_OPTIONS|fileTree\.globalSort|settings\.sortDescription/, "directory sort is no longer rendered in the settings page");
  assert.match(page, /fileTree\.sideBySideDiff/);
  assert.match(page, /fileTree\.enterKeySend/);
  assert.match(page, /fileTree\.sendShortcut/);
  assert.match(page, /fileTree\.newProjectMetaLocation/);
  assert.match(page, /saveSendShortcut/, "the embedded shortcut editor saves through the shared preference action");

  assert.doesNotMatch(page, /settings\.appearance|APPEARANCE_OPTIONS|LOCALE_OPTIONS|settings\.themeDescription|settings\.languageDescription/);
  assert.match(page, /<AccountPanel[\s\S]*?embedded/);
  assert.match(page, /<ControlModeMenuSection embedded \/>/);
  assert.match(page, /<NotificationMenuItem[^>]*embedded/);
  assert.match(page, /<FileTreeSessionNamingPopover[\s\S]*?embedded/);
  assert.match(page, /<FileTreeIdleReleasePopover[\s\S]*?embedded/);
  assert.match(page, /<AboutSettingsSection/);

  const sections = [
    "settings.account",
    "settings.control",
    "settings.notifications",
    "settings.display",
    "settings.filesInput",
    "settings.sessions",
    "settings.agent",
    "settings.nodes",
    "settings.about",
  ].map((key) => page.indexOf(key));
  assert.ok(sections.every((index) => index >= 0), "every settings section label is present");
  assert.deepEqual([...sections].sort((a, b) => a - b), sections, "sections follow the approved order");
  assert.match(page, /<AgentSettingsSection[\s\S]*?ctx=\{ctx\}/, "the Agent section only owns install/update");
  assert.match(page, /<NodeManagerPanel[\s\S]*?embedded/, "node management renders inside the settings page");
  assert.match(page, /showControl \? \(\["control"\] as SettingsSection\[\]\) : \[\]/, "control section hides when control sync is unavailable");

  assert.match(overlays, /settingsOpen/, "the header overlays should own the settings-page open state");
  assert.match(overlays, /<SettingsPage/);
  assert.match(overlays, /<FileTreeSettingsMenu[\s\S]*?sortMode=\{sortMode\}[\s\S]*?onSortModeChange=\{onSortModeChange\}/, "the quick menu receives the shared sort state");
  assert.match(overlays, /onOpenSettings=\{\(\) => setSettingsOpen\(true\)\}/);
  assert.match(overlays, /onOpenAgentConfig=\{\(\) => openAgentConfigFlow\?\.\("config"\)\}/, "the quick menu opens the merged Agent config flow");
  assert.doesNotMatch(overlays, /<AccountPanel|<ControlModeMenuSection|<NotificationMenuItem|<FileTreeAboutDialog|<FileTreeIdleReleasePopover|<FileTreeSessionNamingPopover|<NodeManagerPanel|<AgentLifecyclePopover/);
});