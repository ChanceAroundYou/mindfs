import assert from "node:assert/strict";
import { test } from "vitest";
import fs from "./source-map-fs.mjs";
import path from "node:path";

test("task composer reserved control row", () => {
  // 任务留言输入栏：底部控件行（Agent + 工作流）必须从第一行就占位，
  // 否则单行 -> 多行切换时正文区高度/内边距突变，表现为“少一截/到第二行才补齐”。
  // 修复方式：PromptEditor 暴露 reserveControlRow；ActivityInput 打开它。

  const root = path.resolve(import.meta.dirname, "..");
  const promptEditor = fs.readFileSync(path.join(root, "src/components/editor/PromptEditor.tsx"), "utf8");
  const activityInput = fs.readFileSync(path.join(root, "src/components/task/ActivityInput.tsx"), "utf8");
  const heightHook = fs.readFileSync(path.join(root, "src/components/action/useComposerEditorHeight.ts"), "utf8");

  assert.match(promptEditor, /reserveControlRow\?: boolean;/, "PromptEditor must expose reserveControlRow prop");
  assert.match(
    promptEditor,
    /const multilineLayout = reserveControlRow \|\| isMultiLine;/,
    "reserveControlRow must force the multiline layout from the first line",
  );
  assert.match(
    promptEditor,
    /const insets = composerEditorInsets\(multilineLayout, \(extraControls \? 132 : 96\) \+ extraControlsExtraInset\)/,
    "insets must follow multilineLayout so the reserved control row takes effect",
  );

  assert.match(activityInput, /reserveControlRow/, "task ActivityInput must opt into reserveControlRow");
  assert.match(
    activityInput,
    /extraControlsExtraInset=\{agents && agents\.length > 0 \? 34 : 0\}/,
    "agent selector adds width; reserve extra inset so text doesn't underlap controls",
  );

  assert.match(heightHook, /SINGLE_LINE_HEIGHT = 44/, "single-line editor height stays stable");
  assert.match(heightHook, /MULTI_LINE_BOTTOM_INSET = 44/, "multiline bottom inset reserves the control row");
});
