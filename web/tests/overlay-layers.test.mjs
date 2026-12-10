import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

// 全局浮层（portal 到 document.body 的那些）之间只靠 z-index 排序。设置页是整页
// 浮层，它的确认框 / toast / 更新提示必须能压上去，否则用户要点掉设置页才看得见。
const read = (rel) => fs.readFileSync(path.resolve(import.meta.dirname, "..", rel), "utf8");

function layer(name, src) {
  const match = src.match(new RegExp(`\\b${name}:\\s*(\\d+)`));
  assert.ok(match, `layers.ts 缺少 ${name}`);
  return Number(match[1]);
}

test("global overlay layers stay ordered", () => {
  const src = read("src/shared/layers.ts");
  const panel = layer("panel", src);
  const settings = layer("settings", src);
  const dialog = layer("dialog", src);
  const notice = layer("notice", src);
  const toast = layer("toast", src);
  const popover = layer("popover", src);

  assert.ok(panel < settings, "panel 必须低于设置页");
  assert.ok(settings < dialog, "设置页生成的确认框必须压过设置页");
  assert.ok(dialog <= notice, "通知条不能低于确认框");
  assert.ok(notice <= toast, "toast 是最高频的瞬时提示，不能被其它层盖住");
  assert.ok(toast < popover, "贴控件的菜单仍需高于瞬时提示");

  const css = read("src/components/settings/SettingsPageShell.css");
  const overlay = css.match(/\.settings-page-overlay\s*\{[^}]*z-index:\s*(\d+)/);
  assert.ok(overlay, "设置页 overlay 必须声明 z-index");
  assert.equal(Number(overlay[1]), settings, "SettingsPageShell.css 的层级必须与 Z_LAYER.settings 一致");
});

test("body 级浮层使用层级常量并 portal 到 body", () => {
  const cases = [
    ["src/components/shell/DialogHost.tsx", "dialog"],
    ["src/components/shell/ToastContainer.tsx", "toast"],
    ["src/components/app/ControlModeNotices.tsx", "notice"],
    ["src/components/app/ApkUpdatePrompt.tsx", "dialog"],
    ["src/components/file/FileTreeAboutDialog.tsx", "dialog"],
  ];
  for (const [file, name] of cases) {
    const src = read(file);
    assert.match(src, new RegExp(`zIndex: Z_LAYER\\.${name}\\b`), `${file} 应使用 Z_LAYER.${name}`);
    assert.match(src, /createPortal\(/, `${file} 必须 portal`);
    assert.match(src, /document\.body/, `${file} 必须挂到 document.body`);
  }
});

test("agent 安装/更新派发成功后收起设置页，露出后台终端", () => {
  const actions = read("src/components/file/useAgentLifecycleActions.ts");
  assert.match(actions, /return true;/, "命令派发成功必须返回 true");
  assert.match(actions, /return false;/, "无命令/失败必须返回 false");

  const section = read("src/components/settings/AgentSettingsSection.tsx");
  assert.match(section, /if \(started\) onClose\?\.\(\)/, "成功后应收起设置页");

  const page = read("src/components/settings/SettingsPage.tsx");
  assert.match(page, /AgentSettingsSection[^\n]*onClose=\{onClose\}/, "设置页必须把 onClose 传给 Agent 区块");
});