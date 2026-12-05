import assert from "node:assert/strict";
import { test } from "vitest";
import fs from "./source-map-fs.mjs";
import path from "node:path";

test("task composer control row sits below the editor", () => {
  // 任务留言输入栏：控件行（Agent + 工作流 + 附件 + 发送）放在编辑区下方独立一行。
  // 以前的做法是从第一行起预留 44px 底部留位（reserveControlRow），结果是输入框
  // 至少两行、底部常驻一段空行。现在正文整宽、单行 44px 起自然增高，控件行只随内容
  // 整体下移，不随行数切换重排。

  const root = path.resolve(import.meta.dirname, "..");
  const promptEditor = fs.readFileSync(path.join(root, "src/components/editor/PromptEditor.tsx"), "utf8");
  const activityInput = fs.readFileSync(path.join(root, "src/components/task/ActivityInput.tsx"), "utf8");
  const tokenEditor = fs.readFileSync(path.join(root, "src/components/editor/TokenEditor.tsx"), "utf8");
  const heightHook = fs.readFileSync(path.join(root, "src/components/action/useComposerEditorHeight.ts"), "utf8");

  assert.match(promptEditor, /controlRowBelow\?: boolean;/, "PromptEditor must expose controlRowBelow prop");
  assert.doesNotMatch(promptEditor, /reserveControlRow/, "reserved control row must be gone");
  assert.match(
    promptEditor,
    /const multilineLayout = !controlRowBelow && isMultiLine;/,
    "controlRowBelow must keep the editor in content-driven layout",
  );
  assert.match(
    promptEditor,
    /const insets = controlRowBelow\s*\? \{ rightInset: 14, topInset: 0, bottomInset: 12 \}/,
    "controlRowBelow must drop the inline control inset (full-width text, no bottom reserve)",
  );
  assert.match(promptEditor, /data-testid="composer-control-row"/, "control row renders as its own row below the editor");
  assert.match(promptEditor, /autoGrow=\{controlRowBelow\}/, "controlRowBelow editor grows with content");

  assert.match(activityInput, /controlRowBelow/, "task ActivityInput must opt into controlRowBelow");
  assert.doesNotMatch(activityInput, /reserveControlRow/, "task ActivityInput must not reserve a blank control row");

  assert.match(tokenEditor, /autoGrow\?: boolean;/, "TokenEditor must expose autoGrow");
  assert.match(tokenEditor, /const isSingleLine = bottomInset <= 12 && !autoGrow;/, "autoGrow must not lock to the 44px single-line height");
  assert.match(tokenEditor, /isSingleLine \|\| autoGrow\s*\?\s*"44px"/, "autoGrow min height stays 44px so single-line matches the old height");
  assert.match(tokenEditor, /height: fillHeight \? "100%" : isSingleLine \? "44px" : "auto"/, "autoGrow lets height follow content");

  assert.match(heightHook, /SINGLE_LINE_HEIGHT = 44/, "single-line editor height stays stable");
});

