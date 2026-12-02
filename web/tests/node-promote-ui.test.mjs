import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "vitest";

test("node-promote-ui", () => {
  const root = path.resolve(import.meta.dirname, "..");
  const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");
  const hook = read("src/components/account/useNodeManagerPanel.ts")
    + read("src/components/account/useNodePromote.ts");
  const panel = read("src/components/account/NodeManagerPanel.tsx")
    + read("src/components/account/NodeManagerRow.tsx");
  const zh = read("src/i18n/locales/zh-CN-workspace.ts") + read("src/i18n/locales/zh-CN-nodes.ts");
  const en = read("src/i18n/locales/en-US-workspace.ts") + read("src/i18n/locales/en-US-nodes.ts");

  assert.match(hook, /controlPath\("\/api\/control-plane\/bindings"\)/, "交接账户集合从权威绑定读取");
  assert.match(hook, /controlPath\("\/api\/control-plane\/transfer"\)/, "主控面板调用创建交接");
  assert.match(hook, /account_ids: accountIds/, "创建交接带完整账户集合");
  assert.match(hook, /\/api\/control-plane\/transfer\/\$\{encodeURIComponent\(promote\.id\)\}\/commit/, "确认交接调用 commit");
  assert.match(hook, /\/api\/control-plane\/transfer\/\$\{encodeURIComponent\(promote\.id\)\}\/abort/, "取消交接调用 abort");
  assert.match(hook, /controlPath\(`\/api\/control-plane\/transfer\?_=\$\{Date\.now\(\)\}`\)/, "轮询状态绕过 GET 缓存");
  assert.match(hook, /found\.state/, "跟踪交接状态");

  assert.match(panel, /nodeRole\(node\) === "worker"/, "worker 节点显示接管入口");
  assert.match(panel, /nodeRole\(node\) === "edge"/, "edge 节点也可接管");
  assert.match(hook, /if \(!info\) return !!String\(node\.instanceId \|\| ""\)\.trim\(\)/, "接口不可用时没有设备身份仍不能发起交接");
  assert.match(panel, /disabled=\{promoteBusy \|\| !!promote \|\| !canTakeOver\(node\)\}/, "按钮按服务端资格禁用");
  assert.match(panel, /promote\.state !== "standby"/, "目标就绪前不能提交");
  assert.match(panel, /<PromoteIcon \/>/, "接管入口使用图标而不是 emoji");

  for (const [file, key, text] of [
    [zh, "nodeManager.promoteConfirm", "原主控将降级"],
    [en, "nodeManager.promoteConfirm", "demoted"],
  ]) {
    assert.match(file, new RegExp(`"${key}"`), `${key} 必须存在`);
    assert.ok(file.includes(text), `${key} 文案必须保留风险提示`);
  }
});
