import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

// 远程角色切换走主控的 relay 控制通道：目标节点的本地管理面只接受回环请求，
// 不能经 relay 代理。切主控是另一条路（接管交接有账户绑定与快照状态机）。
// 这里钉住五件事：
//   1. 前端只把 worker / edge 发到 /api/nodes/{id}/role；
//   2. 控制通道下发前必须确认，切换会重启目标并打断回合；
//   3. 超时回执显示「已送达」，人工重启回执单独说明，不伪装成失败；
//   4. 面板的选择器只在有设备身份的非本机节点上出现，主控选项走接管；
//   5. 服务端拒绝远程降级主控，也拒绝把主控当成切换目标。
test("node-role-switch", async () => {
  const root = path.resolve(import.meta.dirname, "..");
  const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

  const service = read("src/services/net/nodeRoleSwitch.ts");
  assert.match(
    service,
    /controlPath\(`\/api\/nodes\/\$\{encodeURIComponent\(id\)\}\/role`\)/,
    "角色切换必须打控制面的节点 role 接口",
  );
  assert.match(service, /method: "POST"/, "角色切换是写操作");
  assert.match(
    service,
    /role: "worker" \| "edge"/,
    "远程接口只接受 worker / edge；controller 走接管流程",
  );
  assert.match(service, /body: JSON\.stringify\(\{ role, force \}\)/, "force 必须原样下发");

  const hook = read("src/components/account/useNodeManagerPanel.ts");
  assert.match(
    hook,
    /const switchRole = async \(node: NodeConnection, target: "worker" \| "edge"\) => \{/,
    "切换入口的参数类型就排除了 controller",
  );
  assert.match(
    hook,
    /nodeManager\.roleSwitchConfirm[\s\S]{0,120}?nodeManager\.roleSwitchAction/,
    "下发前必须用确认框说明会重启节点",
  );
  assert.match(hook, /const res = await switchNodeRole\(node\.id, target\);/, "确认后才发请求");
  assert.match(
    hook,
    /if \(res\.pending\) return t\("nodeManager\.roleSwitchPending"/,
    "超时只说明指令已送达，不能报失败",
  );
  assert.match(
    hook,
    /if \(res\.manual\) return t\("nodeManager\.roleSwitchManual"/,
    "需要人工重启的配置切换要单独提示",
  );

  const row = read("src/components/account/NodeManagerRow.tsx");
  assert.match(
    row,
    /!isSelf && \(nodeRole\(node\) === "worker" \|\| nodeRole\(node\) === "edge"\) \? \(/,
    "运行节点/边缘节点显示远程身份操作区",
  );
  assert.match(
    row,
    /String\(node\.instanceId \|\| ""\)\.trim\(\) \? \([\s\S]*?<Select\s/,
    "只有拿到 relay 设备身份才显示角色选择器",
  );
  assert.match(
    row,
    /nodeManager\.relayIdentityMissing/,
    "没有 relay 身份时说明原因，而不是显示一个必然失败的选择器",
  );
  assert.match(row, /<Select\s/, "角色选择器必须用应用内下拉，不用原生 select");
  assert.match(
    row,
    /if \(target === "controller"\) void startPromote\(node\);\s*else void switchRole\(node, target\);/,
    "主控选项必须走接管流程，其余才走远程切换",
  );
  assert.match(row, /ariaLabel=\{t\("nodeManager\.roleSwitchLabel"\)\}/, "选择器要可被读屏识别");
  assert.match(row, /\{ value: "controller", label: t\("nodeManager\.roleController"\) \}/, "下拉里要有主控选项");

  const zh = read("src/i18n/locales/zh-CN-workspace.ts") + read("src/i18n/locales/zh-CN-nodes.ts");
  const en = read("src/i18n/locales/en-US-workspace.ts") + read("src/i18n/locales/en-US-nodes.ts");
  for (const key of [
    "roleSwitchLabel",
    "roleSwitchHint",
    "roleSwitchConfirm",
    "roleSwitchAction",
    "roleSwitchBusy",
    "roleSwitchPending",
    "roleSwitchManual",
    "roleSwitchDone",
  ]) {
    assert.match(zh, new RegExp(`"nodeManager\\.${key}"`), `zh 缺少 nodeManager.${key}`);
    assert.match(en, new RegExp(`"nodeManager\\.${key}"`), `en 缺少 nodeManager.${key}`);
  }

  const routes = read("../server/internal/api/http_routes.go");
  assert.match(
    routes,
    /Post\("\/api\/nodes\/\{id\}\/role", h\.handleNodeRoleSwitch\)/,
    "服务端路由必须注册在控制面",
  );
  const handler = read("../server/internal/api/http_nodes.go");
  assert.match(
    handler,
    /controller switching must use the takeover flow/,
    "把主控当切换目标时必须引导去接管流程",
  );
  assert.match(
    handler,
    /normalizeRemoteRole\(node\.Role\) == nodeinfo\.RoleController[\s\S]{0,120}?the controller must be handed off with the takeover flow/,
    "主控不能被远程降级，必须先交接",
  );
  assert.match(
    handler,
    /context\.WithTimeout\(r\.Context\(\), 4\*time\.Second\)/,
    "控制通道等待必须有上限，避免请求挂死",
  );

  console.log("node-role-switch.test.mjs: OK");
});