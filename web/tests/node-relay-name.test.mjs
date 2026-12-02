import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

// relay 名字是主控 edges 表里的路由键：改尾名后其它设备从节点表拿到新地址，
// 隧道本身不用重连。这里钉住四件事：
//   1. 改名走控制面接口，不动节点显示名；
//   2. 只允许改尾名，前缀（部署入口）只读；
//   3. 没有 relay 身份的节点给出可读提示，而不是让用户改一个不存在的字段；
//   4. 直连地址不再因为探活失败而拒绝保存。
test("node-relay-name", async () => {
  const root = path.resolve(import.meta.dirname, "..");
  const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

  const service = read("src/services/net/nodeRelay.ts");
  assert.match(
    service,
    /controlPath\(`\/api\/nodes\/\$\{encodeURIComponent\(id\)\}\/relay-name`\)/,
    "改名必须打控制面的节点 relay-name 接口",
  );
  assert.match(service, /method: "POST"/, "改名是写操作");
  assert.match(service, /body: JSON\.stringify\(\{ name \}\)/, "只提交尾名，不提交整条地址");

  const hook = read("src/components/account/useNodeManagerPanel.ts");
  assert.match(
    hook,
    /const RELAY_TAIL_RE = \/\^\[a-z0-9\]\(\?:\[a-z0-9-\]\{0,30\}\[a-z0-9\]\)\?\$\//,
    "尾名必须与服务端 ValidRelayName 同规则：小写字母/数字/连字符，首尾不能是连字符，≤32",
  );
  assert.match(hook, /const marker = "\/relay\/";/, "前缀与尾名的分界必须是 /relay/");
  assert.match(
    hook,
    /if \(relayName\) await renameNodeRelay\(node\.id, relayName\);/,
    "改名必须先于节点表更新，失败时整次保存不落盘",
  );
  assert.match(
    hook,
    /nextRelay !== parts\.name[\s\S]{0,200}?setError\(t\("nodeManager\.relayNameInvalid"\)\)/,
    "非法尾名在发请求前拦下并给出可读原因",
  );
  assert.doesNotMatch(hook, /probeCandidateUrl/, "直连地址完全自由输入，保存前不探活");

  const panel = read("src/components/account/NodeManagerPanel.tsx");
  assert.match(panel, /\{relayParts\(node\)\.base\}/, "relay 前缀只读展示");
  assert.match(
    panel,
    /value=\{draftRelayName\}[\s\S]{0,200}?placeholder=\{t\("nodeManager\.relayTailPlaceholder"\)\}/,
    "只有尾名是可编辑输入",
  );
  assert.match(
    panel,
    /relayParts\(node\)\.base \? \([\s\S]{0,1600}?: \(\s*<div style=\{\{ \.\.\.META_STYLE, fontSize: 10 \}\}>\{t\("nodeManager\.relayNotRegistered"\)\}<\/div>/,
    "未登记 relay 的设备给出提示，而不是空输入框",
  );

  const zh = read("src/i18n/locales/zh-CN-workspace.ts") + read("src/i18n/locales/zh-CN-nodes.ts");
  const en = read("src/i18n/locales/en-US-workspace.ts") + read("src/i18n/locales/en-US-nodes.ts");
  for (const key of ["relayLabel", "relayTailPlaceholder", "relayNameInvalid", "relayNotRegistered"]) {
    assert.match(zh, new RegExp(`"nodeManager\\.${key}"`), `zh 缺少 nodeManager.${key}`);
    assert.match(en, new RegExp(`"nodeManager\\.${key}"`), `en 缺少 nodeManager.${key}`);
  }

  console.log("node-relay-name.test.mjs: OK");
});