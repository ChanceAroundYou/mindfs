import { $createParagraphNode, $createTextNode, $getRoot, $getSelection, $isRangeSelection, createEditor } from "lexical";
import { expect, test } from "vitest";
import { $collapseCommittedComposition } from "../src/components/editor/tokenEditorUtils";

function commit(text: string, from: number, to: number, data: string, next = "") {
  const editor = createEditor({ onError: error => { throw error; } });
  let result!: { selected: string; text: string };
  editor.update(() => {
    const node = $createTextNode(text);
    $getRoot().append($createParagraphNode().append(node));
    node.select(from, to);
    $collapseCommittedComposition(data);
    const selection = $getSelection();
    if (!$isRangeSelection(selection)) throw new Error("missing text selection");
    const selected = selection.getTextContent();
    if (next) selection.insertText(next);
    result = { selected, text: $getRoot().getTextContent() };
  }, { discrete: true });
  return result;
}

test("选词后输入下一段不会覆盖刚上屏的继续", () => {
  expect(commit("继续", 0, 2, "继续", "检查")).toEqual({ selected: "", text: "继续检查" });
});

test("反向选区收在刚提交的词尾，保留后面的文字", () => {
  expect(commit("请验证页面", 3, 1, "验证", "这个")).toEqual({ selected: "", text: "请验证这个页面" });
});

test("取消选词、无关选区和已有光标保持原状", () => {
  expect(commit("继续", 0, 2, "").selected).toBe("继续");
  expect(commit("继续检查", 0, 2, "检查").selected).toBe("继续");
  expect(commit("继续检查", 2, 2, "继续", "做").text).toBe("继续做检查");
});
