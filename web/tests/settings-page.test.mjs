import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

test("settings page owns full preferences while the sidebar menu keeps only quick switches", () => {
  const menu = readFileSync(new URL("../src/components/file/FileTreeSettingsMenu.tsx", import.meta.url), "utf8");
  const page = readFileSync(new URL("../src/components/settings/SettingsPage.tsx", import.meta.url), "utf8");
  const overlays = readFileSync(new URL("../src/components/file/FileTreeHeaderOverlays.tsx", import.meta.url), "utf8");

  assert.match(menu, /onOpenSettings/, "the quick menu should open the settings page");
  assert.match(menu, /settings\.all/);
  assert.doesNotMatch(menu, /FileTreeFontSizeMenu|FileTreeSortOptions|newProjectMetaLocation|gitDiffSideBySide/);

  assert.match(page, /createPortal\([\s\S]*document\.body/);
  assert.match(page, /role="dialog"/);
  assert.match(page, /aria-modal="true"/);
  assert.match(page, /event\.key !== "Escape"/);
  assert.match(page, /settings\.appearance/);
  assert.match(page, /settings\.filesInput/);
  assert.match(page, /APPEARANCE_OPTIONS\.map/);
  assert.match(page, /LOCALE_OPTIONS\.map/);
  assert.match(page, /FONT_SIZE_ROWS\.map/);
  assert.match(page, /DIRECTORY_SORT_OPTIONS\.map/);
  assert.match(page, /fileTree\.sideBySideDiff/);
  assert.match(page, /fileTree\.enterKeySend/);
  assert.match(page, /fileTree\.sendShortcut/);
  assert.match(page, /fileTree\.newProjectMetaLocation/);
  assert.doesNotMatch(page, /common\.save/, "preferences save immediately; no save button should exist");

  assert.match(overlays, /settingsOpen/, "the header overlays should own the settings-page open state");
  assert.match(overlays, /<SettingsPage/);
  assert.match(overlays, /onOpenSettings=\{\(\) => setSettingsOpen\(true\)\}/);
});

test("settings page exposes every available theme in the full page", () => {
  const page = readFileSync(new URL("../src/components/settings/SettingsPage.tsx", import.meta.url), "utf8");
  const options = readFileSync(new URL("../src/components/file/fileTreeMenuOptions.ts", import.meta.url), "utf8");

  assert.match(options, /"meadow"/);
  assert.match(options, /"moss"/);
  assert.match(page, /APPEARANCE_OPTIONS\.map/);
});