import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import path from "node:path";
import { test } from "vitest";
import { WEB_ROOT, rawReadFileSync } from "./source-map.mjs";
import { CSS_MODULES } from "./source-map-modules-css.mjs";

const REPO_ROOT = path.resolve(WEB_ROOT, "..");

function gitShow(repoRelativePath) {
  // 拆分提交后 HEAD 已是 hub；HEAD~1 才是拆分前的单文件。两边都试，取不是 hub 的那份。
  for (const ref of [`HEAD:${repoRelativePath}`, `HEAD~1:${repoRelativePath}`]) {
    try {
      const text = execFileSync("git", ["show", ref], { cwd: REPO_ROOT, encoding: "utf8" });
      if (!/^@import "\.\/?SettingsPage|^@import "\.\/styles\//m.test(text) || !text.includes("import hub")) {
        return text;
      }
    } catch {}
  }
  // fallback: HEAD
  return execFileSync("git", ["show", `HEAD:${repoRelativePath}`], { cwd: REPO_ROOT, encoding: "utf8" });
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

test("index.css 拆分后选择器集合与 HEAD 逐字节一致", () => {
  const head = gitShow("web/src/index.css");
  const actual = stripHubWrapper("src/index.css", flatten("src/index.css"));
  assert.equal(actual, head, "src/index.css 的 hub+partials 拼接结果必须与 HEAD 完全一致");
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
