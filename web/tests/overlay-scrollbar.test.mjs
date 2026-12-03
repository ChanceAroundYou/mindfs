import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

// G-TT 2026-11-30：所有原生滚动条不占布局空间且默认隐藏；
// 需要位置反馈的列表用 FloatingScroll 的浮动拇指，滚动后自动淡出。
const read = (relative) => fs.readFileSync(path.resolve(import.meta.dirname, "../src", relative), "utf8");

test("原生滚动条全局宽高归零并隐藏，Firefox 也走 none", () => {
  const css = read("index.css");
  assert.match(css, /\*\s*\{[\s\S]{0,120}?scrollbar-width:\s*none/);
  assert.match(css, /\*\s*\{[\s\S]{0,120}?-ms-overflow-style:\s*none/);
  assert.match(
    css,
    /::-webkit-scrollbar\s*\{\s*width:\s*0;\s*height:\s*0;\s*display:\s*none;\s*\}/,
    "WebKit 原生滚动条必须零宽零高且不显示",
  );
  assert.doesNotMatch(css, /::-webkit-scrollbar\s*\{\s*width:\s*6px/, "不得再给原生滚动条留 6px");
  assert.doesNotMatch(css, /\.mindfs-ansi-output::-webkit-scrollbar/, "局部滚动条样式不能覆盖全局隐藏");
});

test("右侧会话列表两条路径都用 FloatingScroll，不再直接开原生滚动", () => {
  for (const file of [
    "components/session/SessionList.tsx",
    "components/session/MultiProjectSessionList.tsx",
  ]) {
    const source = read(file);
    assert.match(source, /import \{ FloatingScroll \}/, `${file} 应复用浮动滚动条组件`);
    assert.match(source, /<FloatingScroll style=/, `${file} 的列表应是浮动滚动容器`);
    assert.doesNotMatch(source, /overflow:\s*"auto"/, `${file} 不得再自建原生滚动容器`);
  }
});

test("FloatingScroll 的拇指浮在内容上、不挡点击，停手后自动淡出", () => {
  const source = read("components/common/FloatingScroll.tsx");
  assert.match(source, /className="mindfs-floating-scroll"/, "原生滚动条仍要在 WebKit 侧隐藏");
  assert.match(source, /scrollbarWidth:\s*"none"/, "标准属性也隐藏原生滚动条");
  assert.match(source, /pointerEvents:\s*"none"/, "拇指不能吃掉点击");
  assert.match(source, /window\.setTimeout\(\(\) => setScrolling\(false\), 1200\)/, "停止滚动 1.2s 后自动淡出");
  assert.match(source, /const showThumb = thumb !== null && \(hovered \|\| scrolling\)/, "只在悬停或滚动时露出");
});

test("其他滚动容器不再单独把原生滚动条设成 thin", () => {
  for (const file of [
    "components/action/QueuedMessagesList.tsx",
    "components/action/CandidateDropdown.tsx",
  ]) {
    assert.doesNotMatch(read(file), /scrollbarWidth:\s*"thin"/, `${file} 的 thin 会覆盖全局 none`);
  }
});
