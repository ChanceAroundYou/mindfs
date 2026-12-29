import assert from "node:assert/strict";
import { test } from "vitest";
import fs from "./source-map-fs.mjs";
import path from "node:path";

// 任务留言输入栏复用普通会话输入框的布局：
//   - 控件组绝对定位在右下角，与文本同一行；单行时正文在右侧让位（rightInset 大），
//     折行后控件沉到底部、正文整宽（bottomInset 44）。
//   - 没有 controlRowBelow 的独立控件行，也没有 autoGrow 的「至少两行 + 底部常驻空行」。
// 真实几何由 Playwright 在桌面/移动视口实测，这里钉源码契约。

const root = path.resolve(import.meta.dirname, "..");
const read = (p) => fs.readFileSync(path.join(root, p), "utf8");

test("task composer keeps the normal conversation inline control group", () => {
  const promptEditor = read("src/components/editor/PromptEditor.tsx");
  const messageInput = read("src/components/task/TaskMessageInput.tsx");
  const tokenEditor = read("src/components/editor/TokenEditor.tsx");
  const heightHook = read("src/components/action/useComposerEditorHeight.ts");

  // 同一组 inset 计算：与 ActionBar 共用的 composerEditorInsets，不在任务侧另算。
  assert.match(
    promptEditor,
    /const insets = composerEditorInsets\(isMultiLine, \(extraControls \? 132 : 96\) \+ extraControlsExtraInset\)/,
    "PromptEditor must take insets from the shared composerEditorInsets helper",
  );
  assert.match(heightHook, /rightInset: isMultiLine \? MULTI_LINE_RIGHT_INSET : singleLineRightInset/);
  assert.match(heightHook, /bottomInset: isMultiLine \? MULTI_LINE_BOTTOM_INSET : SINGLE_LINE_BOTTOM_INSET/);

  // 控件组绝对定位在容器右侧：单行时垂直居中于文本行，折行后沉到底部；
  // extraControls（Agent/工作流）与附件/发送同组。
  assert.match(
    promptEditor,
    /bottom: isMultiLine \? "6px" : "50%",[\s\S]{0,260}?transform: isMultiLine \? "none" : "translateY\(50%\)"[\s\S]{0,320}?\{extraControls\}\s*\{actionButtons\}/,
    "all controls live in one absolutely-positioned right-side group (centered on single line, bottom when wrapped)",
  );

  // 旧的两套布局都删干净：独立控件行与自动增高都不许回来。
  for (const src of [promptEditor, messageInput, tokenEditor]) {
    assert.doesNotMatch(src, /controlRowBelow/);
    assert.doesNotMatch(src, /autoGrow/);
  }
  assert.doesNotMatch(promptEditor, /data-testid="composer-control-row"/);

  // 单行仍是 44px 固定高度、底部只留 12px；多行才让出 44px 控件高度。
  assert.match(tokenEditor, /const isSingleLine = bottomInset <= 12;/);
  assert.match(tokenEditor, /height: fillHeight \? "100%" : isSingleLine \? "44px" : "auto"/);
  assert.match(tokenEditor, /isSingleLine\s*\?\s*`\$\{12 \+ topInset\}px \$\{rightInset\}px 12px 14px`/);

  // 任务详情：Agent 选择器（有 agent 目录时）加宽单行右侧留位，避免文字压控件。
  assert.match(messageInput, /extraControlsExtraInset=\{agents && agents\.length > 0 \? 34 : 0\}/);
  assert.match(messageInput, /<TaskComposerControls/);
  const controls = read("src/components/task/TaskComposerControls.tsx");
  assert.match(controls, /<AgentSelector/);
  assert.match(controls, /<WorkflowSelector/);
});