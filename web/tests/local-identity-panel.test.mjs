import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

test("local-identity-panel", async () => {
  const root = path.resolve(import.meta.dirname, "..");
  const view = fs.readFileSync(path.join(root, "src/components/account/LocalIdentitySection.tsx"), "utf8");
  const hook = fs.readFileSync(path.join(root, "src/components/account/useLocalIdentityPanel.ts"), "utf8");

  // 身份区只做摘要 + 入口：完整 profile 切换/重启/交接统一在 /local/ 回环控制台，
  // 避免 React 设置页与 /local/ 两套并存。
  assert.match(view, /export function LocalIdentitySection\(\): React\.ReactElement \| null/, "必须导出可隐藏的组件");
  assert.match(view, /useLocalIdentityPanel\(\)/, "视图必须复用本机身份 hook，不直接碰 service");
  assert.match(view, /panel\.consoleHref/, "必须提供打开 /local/ 回环控制台的入口");
  assert.match(view, /window\.open\(panel\.consoleHref/, "入口必须打开 /local/");
  assert.match(view, /<Button/, "必须复用统一按钮组件");

  // 不再在设置页里重复 profile 切换/重启逻辑（这些只保留在 /local/）。
  assert.doesNotMatch(view, /\/local\/api\/profiles\/activate/, "切换 profile 不得在设置页重复实现");
  assert.doesNotMatch(view, /\/local\/api\/restart/, "重启不应在设置页重复实现");
  assert.doesNotMatch(view, /confirmDialog/, "设置页不再承载破坏性操作确认");
  assert.doesNotMatch(view, /services\/net/, "组件不得直接 import service（架构门禁）");

  // 未配对/pending 的 edge 上，node-info 可能尚未就绪；只要 /local/api/status
  // 可读（回环守卫已证明是本机）就必须展示，不能被 isSelfNodeLocal() 卡掉。
  assert.doesNotMatch(view, /isSelfNodeLocal/, "不得用 isSelfNodeLocal 门控隐藏（未配对 edge 会被误隐藏）");
  assert.match(view, /if \(!panel\.visible\) return null/, "仅在本机状态不可读时隐藏");
  assert.match(hook, /appPath\("\/local\/api\/status"\)/, "hook 必须读取 /local/api/status 作为身份摘要来源");
  assert.match(hook, /appPath\("\/local\/"\)/, "hook 必须提供 /local/ 控制台地址");
  assert.match(hook, /setPhase\("hidden"\)/, "不可达/无权限时应静默隐藏");

  // 展示关键身份字段。
  assert.match(view, /panel\.profileName/, "必须显示当前配置档");
  assert.match(view, /panel\.controllerURL/, "必须显示 controller_url");
  assert.match(view, /normalizeNodeRole\(panel\.role\)/, "必须归一 role 并兼容 legacy control");

  for (const key of [
    "deviceIdentity.title",
    "deviceIdentity.current",
    "deviceIdentity.openConsole",
    "deviceIdentity.openConsoleHint",
    "deviceIdentity.controllerUrl",
  ]) {
    assert.ok(view.includes(`"${key}"`), `组件必须使用 i18n 键 ${key}`);
  }

  console.log("local-identity-panel.test.mjs: OK");
});
