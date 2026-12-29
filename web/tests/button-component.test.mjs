import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

test("button-component", () => {
  const root = path.resolve(import.meta.dirname, "..");
  const button = fs.readFileSync(path.join(root, "src/components/common/Button.tsx"), "utf8");
  const css = fs.readFileSync(path.join(root, "src/index.css"), "utf8");
  const panel = fs.readFileSync(
    path.join(root, "src/components/account/NodeManagerPanel.tsx"),
    "utf8",
  ) + fs.readFileSync(
    path.join(root, "src/components/account/NodeManagerRow.tsx"),
    "utf8",
  );
  const identity = fs.readFileSync(
    path.join(root, "src/components/account/LocalIdentitySection.tsx"),
    "utf8",
  );

  assert.match(button, /export function Button\(/, "必须导出统一按钮");
  assert.match(button, /export function IconButton\(/, "必须导出统一图标按钮");
  for (const variant of ["primary", "secondary", "ghost", "danger"]) {
    assert.match(button, new RegExp(`mindfs-button--\\$\\{variant\\}|mindfs-button--${variant}`));
  }
  assert.match(button, /aria-label=\{label\}/, "图标按钮必须有无障碍名称");
  assert.match(button, /title=\{label\}/, "图标按钮必须有 tooltip");

  assert.match(css, /\.mindfs-button \{[\s\S]*?height: var\(--control-height-sm\);/, "按钮高度必须使用控件尺寸 token");
  assert.match(css, /\.mindfs-button--icon \{[\s\S]*?width: var\(--control-height-sm\);/, "图标按钮必须是同尺寸方形");
  assert.match(css, /\.mindfs-button--primary/, "主按钮必须有统一变体");
  assert.match(css, /\.mindfs-button--danger/, "危险按钮必须有统一变体");

  assert.match(panel, /import \{ Button, IconButton \} from "\.\.\/common\/Button"/, "节点面板必须复用按钮组件");
  assert.match(panel, /<IconButton/, "节点操作必须使用统一图标按钮");
  assert.doesNotMatch(panel, /[↑↓]/, "操作不得继续使用文本箭头");
  assert.match(identity, /import \{ Button \} from "\.\.\/common\/Button"/, "身份区必须复用按钮组件");

  assert.match(
    panel,
    /const statusText = role && status\.text === role\.text \? t\("nodeManager\.online"\) : status\.text;/,
    "角色与状态同词时不得重复显示",
  );
  assert.match(
    identity,
    /window\.open\(panel\.consoleHref/,
    "身份区只保留 /local/ 管理页入口，切换/重启/交接不在设置页重复实现",
  );
  assert.doesNotMatch(
    identity,
    /panel\.profiles\.filter\(/,
    "设置页不再渲染 profile 切换列表（避免与 /local/ 两套并存）",
  );
});
