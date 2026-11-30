import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

// 切换选中时指针从旧行移到新行：旧行的 mouseleave 带着 selected=true 的旧闭包执行。
// 那个分支一旦跳过清位，新一行取消选中后 hovered 仍是 true，旧行留下淡淡的底色，
// 必须重新 hover 再移开才会消失（2026-11-30 用户实测）。
test("session row hover is pure pointer state, not gated by selected", () => {
  const card = read("../src/components/session/SessionCard.tsx");

  assert.match(card, /onMouseEnter=\{\(\) => setHovered\(true\)\}/);
  assert.match(card, /onMouseLeave=\{\(\) => setHovered\(false\)\}/);
  assert.doesNotMatch(
    card,
    /onMouseLeave=\{\(\) => \{\s*if \(!selected && !parentHighlighted\) setHovered\(false\);\s*\}\}/,
    "a selected row must still clear hover on mouseleave; otherwise the stale flag paints after deselection",
  );
});

test("selected background still outranks hover and parent highlight", () => {
  const hook = read("../src/components/session/useSessionCard.ts");

  assert.match(
    hook,
    /const rowBackground = selected\s*\? "var\(--node-row-selected-bg\)"\s*: hovered/,
    "hover must only be a fallback, never override the selected row",
  );
  assert.match(hook, /: parentHighlighted\s*\? "rgba\(0,0,0,0\.03\)"/);
});
