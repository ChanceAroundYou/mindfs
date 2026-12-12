import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

// 「关于」页的各客户端版本与更新入口。
//
// 钉住四件事：
//   1) 版本只能从每个节点的 /health 取 —— worker 的控制面被 403，/api/node-info 拿不到；
//   2) 只有 controller/edge 才去问 /api/app/update（worker 的更新由主控统一分发）；
//   3) 更新按钮走 POST /api/app/update，且先经过确认对话框；
//   4) 视图不直接 import services（数据经 hook 传入），双语 key 不漂移。

test("about lists each client version with per-node updates", async () => {
  const service = readFileSync(new URL("../src/services/update/clientUpdates.ts", import.meta.url), "utf8");
  const hook = readFileSync(new URL("../src/hooks/useClientUpdates.ts", import.meta.url), "utf8");
  const row = readFileSync(new URL("../src/components/file/AboutClientVersions.tsx", import.meta.url), "utf8");
  const about = readFileSync(new URL("../src/components/file/FileTreeAboutDialog.tsx", import.meta.url), "utf8");
  const zh = readFileSync(new URL("../src/i18n/locales/zh-CN-workspace.ts", import.meta.url), "utf8");
  const en = readFileSync(new URL("../src/i18n/locales/en-US-workspace.ts", import.meta.url), "utf8");

  // 版本来源只有一个：/health（公开端点，worker 也回得出来）。
  assert.ok(service.includes('appPath("/health", nodeId)'), "version must come from /health");
  assert.ok(!service.includes('/api/node-info"'), "worker 的 /api/node-info 会 403，不能作版本来源");
  // 更新状态只在 controller/edge 上可查。
  assert.match(service, /role === "controller" \|\| role === "edge"/);
  assert.ok(service.includes('appPath("/api/app/update", nodeId)'));
  // 安装是向目标节点 POST，不是改本机状态。
  assert.match(service, /installClientUpdate[\s\S]{0,200}method: "POST"/);

  // 探测有独立超时，离线节点不能拖住整个列表。
  assert.match(service, /NODE_PROBE_TIMEOUT_MS/);

  // 「最新」按完整构建比较（同 tag 的两个本机构建不能都算最新），
  // 且只有真的拿到 latest_version 才允许显示「已是最新」。
  assert.ok(service.includes("resolveBuildDrift"));
  assert.match(service, /checked: !!latestVersion/);

  // hook 负责确认对话框与 busy 状态。
  assert.ok(hook.includes("confirmDialog"), "install must confirm first");
  assert.ok(hook.includes('t("update.confirmInstall"'));
  assert.ok(hook.includes('t("clientUpdate.failed"'));

  // 视图只接 hook，不直接 import services。
  assert.ok(!row.includes('from "../../services/'), "About view must not import services directly");
  assert.ok(row.includes("useClientUpdates"));
  assert.ok(row.includes('t("clientUpdate.install"'));
  assert.ok(row.includes('t("clientUpdate.unreachable"'));

  // 关于页把服务端节点行与安卓行放进同一区块；安卓行仍只在原生壳出现。
  assert.ok(about.includes("<AboutClientVersions"));
  assert.ok(about.includes('isNativeApp && apkUpdate.supported'));

  // 双语键集同步。
  for (const key of [
    "clientUpdate.title",
    "clientUpdate.refresh",
    "clientUpdate.loading",
    "clientUpdate.unreachable",
    "clientUpdate.unknownVersion",
    "clientUpdate.upToDate",
    "clientUpdate.behind",
    "clientUpdate.diverged",
    "clientUpdate.available",
    "clientUpdate.install",
    "clientUpdate.installing",
    "clientUpdate.workerManaged",
    "clientUpdate.self",
    "clientUpdate.android",
    "clientUpdate.failed",
    "clientUpdate.shellVersion",
    "clientUpdate.forceRefresh",
    "clientUpdate.forceRefreshHint",
  ]) {
    assert.ok(zh.includes('"' + key + '"'), `zh-CN missing ${key}`);
    assert.ok(en.includes('"' + key + '"'), `en-US missing ${key}`);
  }
});