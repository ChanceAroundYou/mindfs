import assert from "node:assert/strict";
import { test } from "vitest";
import { rootViewPropNames } from "./app-root-props-check.mjs";

test("根视图属性检查保留可选字段，并拒绝额外属性和不能静态确认的类型", () => {
  const expected = ["domain", "onGoHome", "session", "state", "view"];
  const source = (type, param = "AppRootViewProps") => `
    export type AppRootViewProps = ${type};
    export function AppRootView(props: ${param}) { return props; }
  `;
  assert.deepEqual(rootViewPropNames(source("{ onGoHome?: () => void; state: unknown; session: unknown; domain: unknown; view: unknown }")), expected);
  assert.notDeepEqual(rootViewPropNames(source("{ onGoHome?: () => void; state: unknown; session: unknown; domain: unknown; view: unknown; extra: unknown }")), expected);
  assert.throws(() => rootViewPropNames(`${source("{ state: unknown }")} @@@`));
  for (const input of [source("{ state: unknown } & Extra"), source("{ [key: string]: unknown }"), source("{ state: unknown }", "Other"), "export type AppRootViewProps = {};"]) {
    assert.throws(() => rootViewPropNames(input));
  }
});
