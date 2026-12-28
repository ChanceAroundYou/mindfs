import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import path from "node:path";
import { test } from "vitest";
import { WEB_ROOT, rawReadFileSync } from "./source-map.mjs";
import { CSS_MODULES } from "./source-map-modules-css.mjs";

const REPO_ROOT = path.resolve(WEB_ROOT, "..");

function isImportHub(text) {
  return /^@import "\.\/?SettingsPage|^@import "\.\/styles\//m.test(text) && text.includes("import hub");
}

function gitShow(repoRelativePath) {
  // 拆分提交本身已是 hub，之后任何提交的 HEAD~1 也会是 hub，所以不能只看 HEAD/HEAD~1。
  // 沿主干（--first-parent）往前找最近一份「拆分前」的单文件：合并进来的任务分支
  // 也可能带着更晚日期的 hub 版本，按日期顺序取第一个会拿到错误基线。
  // 用 pathspec 过滤只保留改过该文件的提交：候选通常只有几十个，
  // 不会因为主干合并变长而被固定窗口截断（曾用 --max-count=200 被合并推出窗口）。
  const revs = execFileSync("git", ["rev-list", "--first-parent", "HEAD", "--", repoRelativePath], {
    cwd: REPO_ROOT,
    encoding: "utf8",
  })
    .split("\n")
    .filter(Boolean);
  for (const rev of revs) {
    try {
      const text = execFileSync("git", ["show", `${rev}:${repoRelativePath}`], {
        cwd: REPO_ROOT,
        encoding: "utf8",
      });
      if (!isImportHub(text)) return text;
    } catch {}
  }
  throw new Error(`${repoRelativePath} 的历史里找不到拆分前的单文件版本`);
}

function flatten(logical) {
  return CSS_MODULES[logical]
    .map((file) => rawReadFileSync(path.join(WEB_ROOT, file), "utf8"))
    .join("");
}

function stripHubWrapper(_logical, text) {
  let out = text;
  out = out.replace(/\/\*[\s\S]*?import hub[\s\S]*?\*\/\n/, ""); // 新增的 hub 头部注释
  out = out.replace(/^@import "\.\/?[^"]+";\n/gm, ""); // 指向拆分 partial 的相对 import
  return out;
}

// G-VY 在拆分后加入公式降级样式。固定新增规则和插入位置，保留对其它字节的检查。
const readableMathErrors = `.markdown-viewer .katex-error-readable {
  color: inherit;
}

.markdown-viewer .katex-error-badge {
  display: inline-block;
  margin-right: 0.45em;
  color: var(--status-bad);
  font-size: 0.78em;
  font-weight: 600;
  line-height: 1.4;
  vertical-align: 0.08em;
  white-space: nowrap;
}

.markdown-viewer .katex-error-source {
  color: inherit;
  white-space: pre-wrap;
}

`;

test("index.css 拼接结果与拆分前基线加 KaTeX 降级样式逐字节一致", () => {
  const original = gitShow("web/src/index.css");
  const marker = ".markdown-document-shell {";
  assert.equal(original.split(marker).length, 2, "拆分前基线应有唯一的样式插入点");
  let expected = original.replace(marker, readableMathErrors + marker);
  // 94ab4bc7 为项目选择菜单新增两个浅色主题的不透明背景。
  for (const [anchor, addition] of [
    ["  --menu-bg: rgba(255, 252, 247, 0.96);\n", "  --menu-solid-bg: #fffdf7;\n"],
    ["  --menu-bg: rgba(246, 248, 241, 0.96);\n", "  --menu-solid-bg: #f6f8f1;\n"],
  ]) {
    assert.equal(expected.split(anchor).length, 2, "主题样式插入点必须唯一");
    expected = expected.replace(anchor, anchor + addition);
  }
  const actual = stripHubWrapper("src/index.css", flatten("src/index.css"));
  assert.equal(actual, expected, "src/index.css 的拼接结果与已确认的样式基线不符");
});

test("SettingsPage.css 拆分后选择器集合与 HEAD 逐字节一致", () => {
  const head = gitShow("web/src/components/settings/SettingsPage.css");
  const actual = stripHubWrapper("src/components/settings/SettingsPage.css", flatten("src/components/settings/SettingsPage.css"));
  assert.equal(actual, head, "SettingsPage.css 的 hub+partials 拼接结果必须与 HEAD 完全一致");
});

test("CSS hub 只包含注释、@import、@source、@tailwind 与空行", () => {
  for (const logical of Object.keys(CSS_MODULES)) {
    const hub = rawReadFileSync(path.join(WEB_ROOT, logical), "utf8");
    const withoutComments = hub.replace(/\/\*[\s\S]*?\*\//g, "");
    for (const line of withoutComments.split(/\r?\n/)) {
      const trimmed = line.trim();
      if (!trimmed) continue;
      assert.match(
        trimmed,
        /^@(import|source)\s+/,
        `${logical} 的 hub 不允许内容规则，只能放 @import/@source：${trimmed}`,
      );
    }
  }
});

test("每个 CSS partial 恰好被一个 hub 引入", () => {
  const seen = new Map();
  for (const [hub, files] of Object.entries(CSS_MODULES)) {
    for (const file of files.slice(1)) {
      const prior = seen.get(file);
      assert.equal(prior, undefined, `${file} 同时被 ${prior} 和 ${hub} 引入`);
      seen.set(file, hub);
      const hubText = rawReadFileSync(path.join(WEB_ROOT, hub), "utf8");
      const rel = file.replace(/^[^/]+\//, "").replace(/^src\//, "");
      // hub 用相对 import，简单断言文件名出现即可
      const base = path.posix.basename(file);
      assert.match(hubText, new RegExp(`@import\\s+"[^"]*${base.replace(".", "\\.")}"`), `${hub} 必须 import ${file}`);
    }
  }
});
