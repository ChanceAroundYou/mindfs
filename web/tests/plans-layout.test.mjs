import { test } from "vitest";
import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

// 计划布局约定：目录即真值。
//
//   docs/plans/      只放 Active 计划（一份文件在这里 = 仍有剩余动作）
//   docs/archive/    完成的计划与设计稿
//   docs/plans/README.md  只定义约定，不列计划
//
// 这三条以前只写在文档里，没人拦。2026-12-17 重组前 README 涨到 26 条 Active、19.8KB，
// 且 4 份计划自称 Active 而索引里没有——同一件事两处真值必然漂移。本文件把约定钉住。

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), "../..");
const read = (rel) => readFileSync(join(ROOT, rel), "utf8");
const exists = (rel) => existsSync(join(ROOT, rel));

/** 递归收集 .md；跳过隐藏目录与依赖目录。 */
function walk(dir) {
  const out = [];
  if (!exists(dir)) return out;
  for (const name of readdirSync(join(ROOT, dir))) {
    const rel = `${dir}/${name}`;
    const st = statSync(join(ROOT, rel));
    if (st.isDirectory()) {
      if (name.startsWith(".")) continue;
      out.push(...walk(rel));
    } else if (name.endsWith(".md")) out.push(rel);
  }
  return out;
}

const ACTIVE_CLAIM = /状态[:：]\s*\**(Active|In progress)\**/i;
/** README 里允许出现的指针：约定本身 + 两份台账。计划文件一律不许点名。 */
const LEDGER_POINTERS = new Set(["README.md", "PLAN_HISTORY.md", "DEPLOY_HISTORY.md"]);

test("plans 索引不列计划，只定义约定", () => {
  const readme = read("docs/plans/README.md");
  const linked = [...readme.matchAll(/\[[^\]]+\]\(([^)]+\.md)\)/g)]
    .map(([, target]) => target.split("#")[0])
    .filter(Boolean)
    .map((t) => resolve(join(ROOT, "docs/plans"), t).slice(ROOT.length + 1))
    .filter((rel) => rel.startsWith("docs/plans/") && !LEDGER_POINTERS.has(rel.slice("docs/plans/".length)));
  assert.deepEqual(
    linked,
    [],
    "docs/plans/README.md 不得点名任何计划文件；Active 由目录内容决定，README 只写约定与台账指针"
  );
  assert.ok(
    readme.includes("目录即真值"),
    "README 必须写明 Active 由目录位置决定"
  );
  assert.ok(
    readme.includes("DEPLOY_HISTORY.md"),
    "README 必须保留指向部署史的指针（AGENTS.md 要求按需读取）"
  );
});

test("docs/plans/ 只放计划与台账，不放设计稿", () => {
  const md = readdirSync(join(ROOT, "docs/plans")).filter((n) => n.endsWith(".md"));
  assert.ok(
    !md.some((n) => n === "specs" || n.endsWith("-specs.md")),
    "设计稿应在 docs/archive/specs/"
  );
  const readmes = md.filter((n) => n.startsWith("README"));
  assert.equal(readmes.length, 1, `docs/plans/ 只应有一个 README.md，实得 ${readmes.join(", ") || "无"}`);
});

test("superpowers 计划树已取消，不得复活", () => {
  assert.ok(!exists("docs/superpowers"), "docs/superpowers/ 已并入 docs/archive/，不应再出现");
  assert.ok(
    !exists("docs/archive/superpowers"),
    "docs/archive/superpowers/ 已拍平为 docs/archive/{plans,specs}/"
  );
  const yaml = read("docs/upstream-customizations.yaml");
  assert.ok(
    !/^\s*-\s+'?docs\/superpowers\//m.test(yaml),
    "清单里不应再有 docs/superpowers/ 路径条目（目录已不存在，会打成 phantom 断言 2）"
  );
});

test("归档里的计划不得自称仍 Active", () => {
  const bad = [];
  for (const rel of [...walk("docs/archive/plans"), ...walk("docs/archive/specs")]) {
    const head = read(rel).split("\n").slice(0, 14).join("\n");
    if (ACTIVE_CLAIM.test(head)) bad.push(rel);
  }
  assert.deepEqual(
    bad,
    [],
    "归档 = 已完成；文首仍写「状态：Active / 实现中」会与目录真值矛盾。历史叙述里的引用不算（只看文首 14 行）"
  );
});

test("Scope 组号校验的扫描目录与计划真值一致", () => {
  const src = read("scripts/internal/scopeid/scopeid.go");
  const m = src.match(/const PlansDir = "([^"]+)"/);
  assert.ok(m, "PlansDir 常量必须存在");
  assert.equal(
    m[1],
    "docs/plans",
    "断言 7 扫的是 Active 计划目录；指向已取消的 superpowers/plans 会让 Scope 校验静默失效"
  );
});