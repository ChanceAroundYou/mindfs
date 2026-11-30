import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

test("local-identity-panel", async () => {
  const root = path.resolve(import.meta.dirname, "..");
  const view = fs.readFileSync(path.join(root, "src/components/account/LocalIdentitySection.tsx"), "utf8");
  const hook = fs.readFileSync(path.join(root, "src/components/account/useLocalIdentityPanel.ts"), "utf8");
  // view 只渲染，数据和副作用在 hook；审查两者合起来的契约。
  const source = `${view}\n${hook}`;

  // 对外契约：一个组件、加载即静默判定可见性。
  assert.match(source, /export function LocalIdentitySection\(\): React\.ReactElement \| null/, "必须导出可隐藏的组件");
  assert.match(source, /appPath\("\/local\/api\/status"\)/, "必须读取 /local/api/status");
  assert.match(source, /appPath\("\/local\/api\/profiles"\)/, "必须读取 /local/api/profiles");
  assert.match(source, /appPath\("\/local\/api\/profiles\/activate"\)/, "切换必须走 activate");
  assert.match(source, /appPath\("\/local\/api\/restart"\)/, "必须提供 restart");
  assert.match(source, /"X-MindFS-Local": "1"/, "写操作必须带 X-MindFS-Local: 1");
  assert.match(source, /"Content-Type": "application\/json"/, "写操作必须声明 JSON");

  // 展示字段：role / active profile / explicit / busy / controller_url / last_error。
  assert.match(source, /normalizeNodeRole\(status\?\.role \|\| status\?\.legacy_role\)/, "必须归一 role 并兼容 legacy control");
  assert.match(source, /status\?\.profile\?\.name/, "必须显示当前配置档");
  assert.match(source, /status\?\.profile\?\.explicit/, "必须显示 explicit 模式");
  assert.match(source, /status\?\.busy/, "必须显示 busy");
  assert.match(source, /status\?\.controller_url/, "必须显示 controller_url");
  assert.match(source, /status\?\.state\?\.last_error/, "必须显示 last_error");
  assert.match(source, /deviceIdentity\.explicit/, "explicit 必须有文案");
  assert.match(source, /deviceIdentity\.busy/, "busy 必须有文案");
  assert.match(source, /deviceIdentity\.lastError/, "last_error 必须有文案");
  assert.match(source, /deviceIdentity\.controllerUrl/, "controller_url 必须有文案");

  // 写操作：确认 + 成功提示 + 409/422 回显后端文本。
  assert.match(source, /confirmDialog\(\{ message: t\("deviceIdentity\.confirmSwitch", \{ name \}\) \}\)/, "切换前必须确认");
  assert.match(source, /confirmDialog\(\{ message: t\("deviceIdentity\.confirmRestart"\) \}\)/, "重启前必须确认");
  assert.match(source, /JSON\.stringify\(\{ name, force: Boolean\(status\?\.busy\), restart: true \}\)/, "busy 必须带 force=true，否则 409 让 UI 永远切不动");
  assert.match(source, /result\.requires_manual \|\| \(result\.restart_requested && !result\.restarting\)/, "请求了但未重启成功必须判为需要手动重启");
  assert.equal((source.match(/setNotice\(needsManualRestart\(result\) \? t\("deviceIdentity\.restartNeeded"\) : t\("deviceIdentity\.switched"\)\)/g) || []).length, 2, "activate 和 restart 两条成功分支都必须按响应结果选择提示");
  assert.equal((source.match(/protectedJSON<LocalActionResult>/g) || []).length, 2, "两个写请求都要消费响应体");
  assert.match(source, /e\.status === 409 \|\| e\.status === 422/, "409/422 必须显示后端错误文本");

  // 远程访问 / 旧版本：整段静默隐藏，不弹错误条。
  assert.match(source, /403\/404/, "403/404 分支必须写明");
  assert.match(source, /setPhase\("hidden"\)/, "加载失败必须隐藏整段");
  assert.doesNotMatch(source, /window\.confirm/, "不得使用 window.confirm");
  assert.doesNotMatch(source, /document\.createElement/, "不引入 jsdom 依赖");

  for (const key of [
    "deviceIdentity.title",
    "deviceIdentity.current",
    "deviceIdentity.active",
    "deviceIdentity.switch",
    "deviceIdentity.restart",
    "deviceIdentity.restartNeeded",
    "deviceIdentity.unavailable",
    "deviceIdentity.confirmSwitch",
    "deviceIdentity.confirmRestart",
    "deviceIdentity.switched",
  ]) {
    assert.ok(source.includes(`"${key}"`), `组件必须使用 i18n 键 ${key}`);
  }

  console.log("local-identity-panel.test.mjs: OK");
});