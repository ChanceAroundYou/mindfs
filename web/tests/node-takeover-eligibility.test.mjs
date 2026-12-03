import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "vitest";

// 「接管」按钮曾经只看 instanceId：生产上 pc-wsl 带着与 Windows edge 共用的
// 陈旧 instanceId，按钮亮着，服务端却因为没有有效 relay 凭据拒绝创建。
// 这一组钉住：资格由服务端同一套校验回答，UI 显示可读原因，主控行补 role。
test("接管资格由服务端判定，不可用原因只放在提示里", () => {
  const root = path.resolve(import.meta.dirname, "..");
  const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

  // http_nodes.go 与按职责拆出的 http_nodes_takeover.go 合起来才是这一段的正文：
  // 角色补齐在主文件，资格判定在 takeover 兄弟文件。
  const nodesMain = read("../server/internal/api/http_nodes.go");
  const serverNodes =
    nodesMain + read("../server/internal/api/http_nodes_takeover.go");
  const routes = read("../server/internal/api/http_routes.go");
  const manager = read("../server/internal/controlsync/transfer_manager.go");
  const apiInterface = read("../server/internal/api/http_control_plane_transfer.go");
  const goTest = read("../server/internal/api/http_nodes_takeover_test.go");
  const hook = read("src/components/account/useNodeManagerPanel.ts");
  const panel = read("src/components/account/NodeManagerPanel.tsx") + read("src/components/account/NodeManagerRow.tsx");
  const service = read("src/services/net/nodeEligibility.ts");
  const zh = read("src/i18n/locales/zh-CN-workspace.ts") + read("src/i18n/locales/zh-CN-nodes.ts");
  const en = read("src/i18n/locales/en-US-workspace.ts") + read("src/i18n/locales/en-US-nodes.ts");

  // ——— 服务端：主控行补角色，但不回写共享节点表 ———
  const stampStart = nodesMain.indexOf("func (h *HTTPHandler) stampSelfRole");
  const stampEnd = nodesMain.indexOf("// handleNodeRelayName");
  assert.ok(stampStart > 0 && stampEnd > stampStart, "必须存在独立的角色补齐函数");
  const stamp = nodesMain.slice(stampStart, stampEnd);
  assert.match(serverNodes, /stampSelfRole\(store\.List\(\)\)/, "节点列表必须补本进程角色");
  assert.match(stamp, /node\.Role = role/, "只给缺少 role 的自己那一行补值");
  assert.doesNotMatch(stamp, /store\.Upsert|store\.Replace|store\.SetRelay/, "角色是进程事实，不得写回共享表");
  assert.match(goTest, /TestNodesListStampsSelfRoleWithoutPersisting/);

  // ——— 服务端：资格与 transfer create 同一套校验 ———
  assert.match(routes, /\/api\/nodes\/takeover-eligibility/, "必须注册资格端点");
  assert.match(apiInterface, /CanTarget\(ctx context\.Context, instanceID, role string\) \(bool, error\)/);
  assert.match(manager, /func \(m \*TransferManager\) CanTarget\(/, "TransferManager 必须实现资格查询");
  assert.match(manager, /registeredTransferTarget\(/, "资格必须复用 create 的注册校验");
  assert.match(serverNodes, /takeoverReasonNoInstance/);
  assert.match(serverNodes, /takeoverReasonUnregistered/);
  assert.match(goTest, /TestNodesTakeoverEligibilityReasons/);

  // ——— 前端：服务端资格优先，接口失败才回落 ———
  assert.match(service, /controlPath\("\/api\/nodes\/takeover-eligibility"\)/);
  assert.match(hook, /fetchTakeoverEligibility\(\)/);
  assert.match(hook, /if \(!info\) return !!String\(node\.instanceId \|\| ""\)\.trim\(\)/, "接口不可用时才回落旧判据");
  assert.match(hook, /return info\.canTakeOver/);
  assert.match(panel, /disabled=\{promoteBusy \|\| !!promote \|\| !canTakeOver\(node\)\}/, "按钮必须按服务端资格禁用");
  assert.doesNotMatch(panel, /disabled=\{promoteBusy \|\| !!promote \|\| !node\.instanceId\}/, "不得只看 instanceId");

  // ——— 前端：原因、身份标记、对齐 ———
  assert.doesNotMatch(panel, /takeoverUnavailable", \{ reason/, "不再把不可用原因铺在行内");
  assert.match(panel, /title=\{takeoverReason\(node\) \|\| undefined\}/, "原因留在按钮提示里");
  assert.match(panel, /t\("nodeManager\.relayIdentityMissing"\)/, "没有 relay 身份时给出可读说明");
  assert.match(panel, /gap: 6, flexWrap: "nowrap"/, "身份操作行不换行");
  assert.match(panel, /gap: 2, flexWrap: "nowrap"/, "图标操作行不换行，移动按钮成组");
  assert.match(panel, /t\("nodeManager.thisDevice"\)/, "本机行保留本机标记");
  assert.match(panel, /t\("nodeManager.currentNode"\)/, "远端访问时标为当前节点");
  assert.match(panel, /maxWidth: 280/, "提示行限制宽度，避免撑坏布局");
  assert.match(hook, /forgetNodeInstanceId/, "探活没有 instanceId 时清掉陈旧身份");
  assert.match(hook, /case "not_registered":/, "原因必须映射成可读文案");
  assert.match(hook, /case "no_instance":/);

  // ——— 文案两端一致 ———
  for (const key of [
    "nodeManager.takeoverUnavailable",
    "nodeManager.takeoverReasonNoInstance",
    "nodeManager.takeoverReasonUnknownRole",
    "nodeManager.takeoverReasonNotRegistered",
    "nodeManager.relayIdentityMissing",
    "nodeManager.currentNode",
  ]) {
    assert.ok(zh.includes(`"${key}"`), `zh 缺少 ${key}`);
    assert.ok(en.includes(`"${key}"`), `en 缺少 ${key}`);
  }
  assert.match(zh, /目标节点需在本机确认/);
  assert.match(en, /must confirm locally/);
});