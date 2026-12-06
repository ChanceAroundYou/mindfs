import { test } from "vitest";
import assert from "node:assert/strict";
import { normalizeMarkdownMathDelimiters } from "../src/components/common/markdownUtils.ts";

// Antigravity/Gemini 常把 display math 写成 `$$内容` 开、`内容$$` 闭（定界符与公式
// 同一行）。remark-math 只认独占整行的 `$$`：这样一对定界符会让 flow math 从第一行
// 一路吞到 EOF，整条消息变成一个 KaTeX 错误块。规范化后两个定界符都必须独占一行。
test("normalize display math: opening $$ with content on the same line", () => {
  const input = [
    "### 定义",
    "",
    "$$M_\\infty(a)_{kl}=",
    "\\begin{cases}",
    "  0, & |a_k||a_l|=0,",
    "\\end{cases}",
    "\\qquad g_{kl}=\\gcd(k,l),$$",
    "配距离 $D_\\infty(a,b)$。",
  ].join("\n");

  const output = normalizeMarkdownMathDelimiters(input);
  const lines = output.split("\n");
  assert.equal(lines[2], "$$");
  assert.equal(lines[3], "M_\\infty(a)_{kl}=");
  assert.equal(lines[7], "\\qquad g_{kl}=\\gcd(k,l),");
  assert.equal(lines[8], "$$");
  assert.equal(lines[9], "配距离 $D_\\infty(a,b)$。");
});

test("normalize display math: closing $$ at end of a content line", () => {
  const input = [
    "$$\nc\\,\\delta^{1/10} \\le \\Gamma",
    "\\le C\\,\\delta^{-1/3}\\sqrt{\\log(e^2/\\delta)}.$$",
    "- 下一个条目",
  ].join("\n");

  const output = normalizeMarkdownMathDelimiters(input);
  assert.equal(
    output,
    ["$$\nc\\,\\delta^{1/10} \\le \\Gamma", "\\le C\\,\\delta^{-1/3}\\sqrt{\\log(e^2/\\delta)}.", "$$", "- 下一个条目"].join("\n"),
  );
});

test("normalize display math: leaves canonical, inline and code forms untouched", () => {
  const canonical = "$$\nx^2\n$$\n之后";
  assert.equal(normalizeMarkdownMathDelimiters(canonical), canonical);

  const inline = "同一行的 $$x^2$$ 与 $y$ 保持原样";
  assert.equal(normalizeMarkdownMathDelimiters(inline), inline);

  const fenced = ["```md", "$$x^2=", "$$", "```"].join("\n");
  assert.equal(normalizeMarkdownMathDelimiters(fenced), fenced);

  const inlineCode = "示例 `$$x=";
  assert.equal(normalizeMarkdownMathDelimiters(inlineCode), inlineCode);
});

test("normalize display math: \[ \] and \( \) delimiters still convert", () => {
  assert.equal(normalizeMarkdownMathDelimiters("\\[\nx^2\n\\]"), "$$\nx^2\n$$");
  assert.equal(normalizeMarkdownMathDelimiters("行内 \\(x^2\\) 公式"), "行内 $x^2$ 公式");
});