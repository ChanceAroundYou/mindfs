import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

test("settings page owns persistent controls while the sidebar menu keeps only quick actions", () => {
  const menu = readFileSync(new URL("../src/components/file/FileTreeSettingsMenu.tsx", import.meta.url), "utf8");
  const page = readFileSync(new URL("../src/components/settings/SettingsPage.tsx", import.meta.url), "utf8");
  const overlays = readFileSync(new URL("../src/components/file/FileTreeHeaderOverlays.tsx", import.meta.url), "utf8");

  assert.match(menu, /onOpenSettings/, "the quick menu should open the settings page");
  assert.match(menu, /settings\.all/);
  assert.doesNotMatch(menu, /APPEARANCE_OPTIONS|LOCALE_OPTIONS|FileTreeFontSizeMenu|FileTreeSortOptions|newProjectMetaLocation|gitDiffSideBySide/);
  assert.doesNotMatch(menu, /settings\.quick|settings\.appearance/, "theme and language quick switches are removed");

  assert.match(page, /createPortal\([\s\S]*document\.body/);
  assert.match(page, /role="dialog"/);
  assert.match(page, /aria-modal="true"/);
  assert.match(page, /event\.key !== "Escape"/);
  assert.match(page, /settings\.filesInput/);
  assert.match(page, /FONT_SIZE_ROWS\.map/);
  assert.match(page, /DIRECTORY_SORT_OPTIONS\.map/);
  assert.match(page, /fileTree\.sideBySideDiff/);
  assert.match(page, /fileTree\.enterKeySend/);
  assert.match(page, /fileTree\.sendShortcut/);
  assert.match(page, /fileTree\.newProjectMetaLocation/);
  assert.doesNotMatch(page, /common\.save/, "preferences save immediately; no page-level save button should exist");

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
    "settings.about",
  ].map((key) => page.indexOf(key));
  assert.ok(sections.every((index) => index >= 0), "every settings section label is present");
  assert.deepEqual([...sections].sort((a, b) => a - b), sections, "sections follow the approved order");
  assert.match(page, /showControl \? \(\["control"\] as SettingsSection\[\]\) : \[\]/, "control section hides when control sync is unavailable");

  assert.match(overlays, /settingsOpen/, "the header overlays should own the settings-page open state");
  assert.match(overlays, /<SettingsPage/);
  assert.match(overlays, /onOpenSettings=\{\(\) => setSettingsOpen\(true\)\}/);
  assert.doesNotMatch(overlays, /<AccountPanel|<ControlModeMenuSection|<NotificationMenuItem|<FileTreeAboutDialog|<FileTreeIdleReleasePopover|<FileTreeSessionNamingPopover/);
});