import assert from "node:assert/strict";
import path from "node:path";
import ts from "typescript";
import { test } from "vitest";
import { rawReadFileSync, WEB_ROOT } from "./source-map.mjs";

// AppRootView 的直接 props 预算。
//
// 拆 bundles 之前它是四层 hook 返回类型的交叉，用 TS 类型检查器实测 = **495 个字段**
// （状态层 311 + 会话层 97 + 领域层 50 + 视图层 30 + onGoHome），任何一层加一个字段，
// 根视图的契约就自己变宽。现在按域传：`onGoHome` + `state` / `session` / `domain` / `view`。
// 计数用类型定义而不是正则 —— 字段数由 checker 给出，改类型就会反映到这里。
const budget = 100;

let cached = null;

function propsFieldCount() {
  if (cached) return cached;
  const configPath = path.join(WEB_ROOT, "tsconfig.json");
  const parsed = ts.parseJsonConfigFileContent(
    ts.readConfigFile(configPath, ts.sys.readFile).config,
    ts.sys,
    WEB_ROOT,
  );
  const program = ts.createProgram(parsed.fileNames, { ...parsed.options, noEmit: true });
  const checker = program.getTypeChecker();
  const source = program.getSourceFile(path.join(WEB_ROOT, "src/app/AppRootView.tsx"));
  for (const statement of source.statements) {
    if (!ts.isFunctionDeclaration(statement)) continue;
    if (statement.name?.text !== "AppRootView") continue;
    const parameter = statement.parameters[0];
    const type = checker.getTypeAtLocation(parameter);
    cached = { fields: type.getProperties() };
    return cached;
  }
  throw new Error("AppRootView 函数声明未找到");
}

test("AppRootView 直接 props 字段数 ≤100", { timeout: 180000 }, () => {
  const { fields } = propsFieldCount();
  assert.ok(
    fields.length <= budget,
    `AppRootView 直接 props ${fields.length} 个，超过预算 ${budget}：${fields.map((f) => f.getName()).join(", ")}`,
  );
  assert.deepEqual(
    fields.map((f) => f.getName()).sort(),
    ["domain", "onGoHome", "session", "state", "view"],
  );
});

test("App.tsx 按域传参，不再把四层展开进 AppRootView", () => {
  const app = rawReadFileSync(path.join(WEB_ROOT, "src/App.tsx"), "utf8");
  assert.match(app, /<AppRootView onGoHome=\{onGoHome\} state=\{l1\} session=\{l2\} domain=\{l3\} view=\{l4\} \/>/);
  assert.doesNotMatch(app, /<AppRootView[^>]*\{\.\.\.l1\}/, "四层展开会让直接 props 重新变成几百个字段");
});

test("AppRootView 内部按层点名取用，不再从合并后的 props 里抓", { timeout: 180000 }, () => {
  const source = rawReadFileSync(path.join(WEB_ROOT, "src/app/AppRootView.tsx"), "utf8");
  const tail = source.slice(source.indexOf("export function AppRootView"));
  assert.match(tail, /const \{ onGoHome, state, session, domain, view \} = props;/);
  for (const layer of ["state", "session", "domain", "view"]) {
    assert.ok(
      new RegExp(`\\} = ${layer};`).test(tail),
      `AppRootView 必须从 ${layer} 包里取用该层的字段`,
    );
  }
});
