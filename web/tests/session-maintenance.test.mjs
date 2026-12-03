import assert from "node:assert/strict";
import { test } from "vitest";
import { rawReadFileSync } from "./source-map.mjs";
import {
  agentDisplayName,
  formatMaintenanceBytes,
  maintenanceCanRescue,
  maintenanceCapabilities,
  maintenanceReadings,
  maintenanceReclaim,
  maintenanceStatus,
  sumRescuePreviews,
} from "../src/shared/sessionMaintenance.ts";
import { canRepointSession } from "../src/services/session/sessionMaintenanceApi.ts";

const read = (path) => rawReadFileSync(new URL(path, import.meta.url), "utf8");
const shared = read("../src/shared/sessionMaintenance.ts");
const service = read("../src/services/session/sessionMaintenanceApi.ts");
const hook = read("../src/hooks/useSessionMaintenance.ts");
const sessionPanel = read("../src/components/session/SessionMaintenancePanel.tsx");
const healthPanel = read("../src/components/app/SessionHealthPanel.tsx");
const headerMenu = read("../src/components/session/SessionHeaderMenu.tsx");
const fileMenu = read("../src/components/file/FileTreeHeaderOverlays.tsx");
const appRoot = read("../src/app/AppRootView.tsx");
const zh = read("../src/i18n/locales/zh-CN-sessions.ts");
const en = read("../src/i18n/locales/en-US-sessions.ts");

const entry = (overrides) => ({
  session_key: "s-1",
  agent: "claude",
  bytes: 1000,
  lines: 10,
  image_bytes: 0,
  runtime_missing: false,
  ...overrides,
});

test("维护只看当前会话：诊断带 session 参数，前端不再拉全库/运行时清单", () => {
  assert.match(service, /params\.set\("session", sessionKey\)/);
  assert.match(service, /fetchMaintenanceDiagnose\([\s\S]*sessionKey[\s\S]*\)/);
  assert.match(hook, /api\.fetchMaintenanceDiagnose\(\s*target\.rootId,\s*target\.nodeId,\s*target\.sessionKey,?\s*\)/);
  assert.doesNotMatch(hook, /rootIds|RuntimeIssue|sweepRuntime|fetchRuntimeIssues/);
  assert.doesNotMatch(service, /runtime-issues|sweepRuntimeIssues|cleanMaintenanceLocks/);
  assert.doesNotMatch(healthPanel, /rootIds|mergeHealthRows|sortHealthRows|filterHealthRows|focusHealthRow/);
  assert.doesNotMatch(healthPanel, /sessionHealth\.(others|sort|filter|summary|sweep|otherActions)/);
  assert.doesNotMatch(sessionPanel, /actionableMaintenanceGroups|OtherSessionRow|sessionMaintenance\.others|maintenanceGroup/);
});

test("字节格式与能力文案可独立验证", () => {
  assert.equal(formatMaintenanceBytes(0), "0 B");
  assert.equal(formatMaintenanceBytes(999), "999 B");
  assert.equal(formatMaintenanceBytes(1000), "1.0 KB");
  assert.equal(formatMaintenanceBytes(1_234_000), "1.2 MB");
  assert.equal(formatMaintenanceBytes(-1), "—");

  assert.deepEqual(maintenanceCapabilities(entry({})), { cleanImages: false, purgeEmpty: true });
  assert.deepEqual(maintenanceCapabilities(entry({ image_bytes: 10 })), { cleanImages: true, purgeEmpty: true });
  assert.deepEqual(maintenanceCapabilities(entry({ image_bytes: 10, error: "x" })), {
    cleanImages: false,
    purgeEmpty: false,
  });
});

test("repoint 能力只判 root 与 running，服务端负责其它 harness 的可读错误", () => {
  assert.equal(canRepointSession({ rootId: "r1" }), true);
  assert.equal(canRepointSession({ rootId: "r1", running: true }), false);
  assert.equal(canRepointSession({ rootId: "" }), false);
  assert.equal(canRepointSession(null), false);
  assert.match(service, /canRepointSession/);
  assert.match(service, /可读错误/);
});

test("回收前后按结果累加，重复结果不能把 before 减成负数", () => {
  const result = maintenanceReclaim(1000, [
    { path: "a", reclaimed_bytes: 300, removed_images: 2 },
    { path: "b", reclaimed_bytes: 200, removed_images: 1 },
  ]);
  assert.deepEqual(result, {
    before: 1000,
    after: 500,
    reclaimed: 500,
    removedImages: 3,
    purged: false,
  });
  assert.equal(maintenanceReclaim(100, [{ path: "x", reclaimed_bytes: 500, purged: true }]).after, 0);
});

test("HTTP 封装钉住端点与破坏性动作的双保险", () => {
  for (const endpoint of [
    "/api/sessions/maintenance/diagnose",
    "/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/images/clean",
    "/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/purge",
    "/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/rescue/preview",
    "/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/rescue",
    "/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/restore",
  ]) {
    assert.ok(service.includes(endpoint), `service 缺少 ${endpoint}`);
  }
  assert.ok(service.includes("{ confirm: true }"), "purge 必须 confirm:true");
  assert.ok(service.includes("root_id: rootId"), "写请求必须带 root_id");
  assert.match(service, /encodeURIComponent\(sessionKey\)/);
  assert.ok(!service.includes("locks/clean"), "全库陈旧锁清理已从 UI 撤下");
});

test("三层拆分：视图只经 hook，事件名由 shared 唯一定义", () => {
  for (const panel of [sessionPanel, healthPanel, fileMenu]) {
    assert.ok(!/from ["'][^"']*services\//.test(panel), "view 不许 import services");
  }
  assert.match(sessionPanel, /useSessionMaintenance\(\{ mode: "session" \}\)/);
  assert.match(healthPanel, /useSessionMaintenance\(\{ mode: "health" \}\)/);
  assert.match(hook, /from ["']\.\.\/services\/session\/sessionMaintenanceApi["']/);
  assert.match(hook, /window\.addEventListener\(eventName, onOpen\)/);
  assert.match(hook, /mode === "session" \? SESSION_MAINTENANCE_EVENT : SESSION_HEALTH_EVENT/);
  assert.match(headerMenu, /new CustomEvent\(\s*SESSION_MAINTENANCE_EVENT/);
  assert.match(headerMenu, /new CustomEvent\(\s*SESSION_HEALTH_EVENT/);
  assert.doesNotMatch(fileMenu, /SESSION_HEALTH_EVENT/, "会话体检入口已迁到会话标题栏 ⋯ 菜单");
  assert.match(appRoot, /<SessionHealthPanel \/>/);
  assert.match(appRoot, /<SessionMaintenancePanel \/>/);
});

test("无损边界与确认：没有 commit 按钮、没有剥思考/截负载、purge 两步确认", () => {
  const code = shared + service + hook + sessionPanel + healthPanel;
  // "--drop-tools" 只作为注释里明确禁止的动作出现，不作为可执行参数出现。
  for (const forbidden of ["drop_tools", "strip_thinking", "stripThinking", "truncateTool", "commitSession", "提交修改"]) {
    assert.ok(!code.includes(forbidden), `不该出现 ${forbidden}`);
  }
  assert.match(sessionPanel, /t\("sessionMaintenance\.confirmPurge"\)/);
  assert.match(sessionPanel, /t\("sessionMaintenance\.confirmCleanImages"\)/);
  assert.match(sessionPanel, /t\("sessionMaintenance\.purgeEmpty"\)/);
  assert.match(sessionPanel, /t\("sessionMaintenance\.cleanImages"\)/);
  assert.ok(!/t\("sessionMaintenance\.[^"]*commit/.test(sessionPanel));
});

test("双语键齐备且无漂移", () => {
  const keys = [...zh.matchAll(/"(sessionMaintenance\.[^"]+|sessionHealth\.[^"]+|session\.changeDirNoRoot)":/g)].map((match) => match[1]);
  assert.ok(keys.length >= 40, `维护相关键太少：${keys.length}`);
  for (const key of keys) {
    assert.ok(en.includes(`"${key}":`), `en-US missing ${key}`);
  }
  const enKeys = [...en.matchAll(/"(sessionMaintenance\.[^"]+|sessionHealth\.[^"]+|session\.changeDirNoRoot)":/g)].map((match) => match[1]);
  assert.deepEqual([...keys].sort(), [...enKeys].sort());
});

const heavyEntry = (patch) => entry({ agent: "codex", bytes: 1_200_000, ...patch });

test("读数与来源各自带标签，不再把两个 0 B 串成 ·0B·0B", () => {
  const clean = heavyEntry({});
  assert.deepEqual(
    maintenanceReadings(clean).map((reading) => reading.key),
    ["transcript"],
  );
  const heavy = heavyEntry({ image_bytes: 201_000, attachment_bytes: 3_400_000 });
  const readings = maintenanceReadings(heavy);
  assert.deepEqual(
    readings.map((reading) => reading.key),
    ["transcript", "images", "attachments"],
  );
  assert.equal(readings[1].value, "201 KB");
  assert.equal(readings[2].value, "3.4 MB");
  assert.deepEqual(
    maintenanceReadings(entry({ unsupported: "no adapter" })),
    [],
    "unsupported harness must not show a fake 0 B reading",
  );
  assert.equal(agentDisplayName("codex"), "Codex");
  assert.equal(agentDisplayName("dsh"), "DSH");
  assert.equal(agentDisplayName("custom"), "custom");
});

test("状态只取一个主状态，优先级从影响继续使用到正常", () => {
  assert.equal(maintenanceStatus(entry({ error: "boom" })).key, "sessionMaintenance.status.error");
  assert.equal(maintenanceStatus(entry({ unsupported: "no adapter" })).key, "sessionMaintenance.status.unsupported");
  assert.equal(maintenanceStatus(entry({ runtime_missing: true })).key, "sessionMaintenance.status.runtimeMissing");
  assert.equal(maintenanceStatus(entry({}), true).key, "sessionMaintenance.status.running");
  assert.equal(maintenanceStatus(entry({ image_bytes: 1 })).key, "sessionMaintenance.status.contextHeavy");
  assert.equal(maintenanceStatus(entry({})).key, "sessionMaintenance.status.ok");
  assert.equal(maintenanceCanRescue(entry({ attachment_bytes: 1 })), true);
  assert.equal(maintenanceCanRescue(entry({ unsupported: "no" })), false);
});

test("救援预览合计逐字段累加，备份路径取第一份非空", () => {
  const totals = sumRescuePreviews([
    { path: "a", images: 2, image_bytes: 100, attachments: 1, attachment_bytes: 40, reclaimed_bytes: 140 },
    { path: "b", attachments: 3, attachment_bytes: 60, reclaimed_bytes: 60, backup_path: "/tmp/a.bak" },
    { path: "c", images: 1, image_bytes: 20, backup_path: "/tmp/c.bak" },
  ]);
  assert.deepEqual(totals, {
    images: 3,
    imageBytes: 120,
    attachments: 4,
    attachmentBytes: 100,
    reclaimed: 200,
    backupPath: "/tmp/a.bak",
  });
});

test("面板先预览再执行：救援按钮不在预览出现前渲染", () => {
  assert.match(sessionPanel, /rescue\.preview/);
  assert.match(sessionPanel, /rescue\.apply/);
  assert.match(sessionPanel, /previewRescue/);
  assert.match(sessionPanel, /rescue\.confirmRestore/);
  assert.match(service, /maintenance\/rescue\/preview/);
  assert.match(service, /maintenance\/restore/);
  assert.match(hook, /previewSessionRescue/);
});

test("体检只取当前 session_key，清洁会话也同样展示", () => {
  assert.match(healthPanel, /control\.report\?\.sessions\.find\(\(item\) => item\.session_key === target\?\.sessionKey\)/);
  assert.match(healthPanel, /maintenanceStatus\(entry, !!target\?\.running\)/);
  assert.match(healthPanel, /maintenanceReadings\(entry\)/);
  assert.match(healthPanel, /disabled=\{!target\?\.sessionKey\}/);
});

test("面板正文有统一左右内边距，窄屏同样生效", () => {
  for (const panel of [healthPanel, sessionPanel]) {
    assert.match(panel, /padding: "12px 14px 16px"/);
  }
});

test("体检事件携带当前会话身份，复制按钮是容器右上角的纯图标", () => {
  assert.match(headerMenu, /new CustomEvent\(SESSION_HEALTH_EVENT,\s*\{[\s\S]*detail:/);
  assert.match(headerMenu, /sessionKey,\s*rootId: rootId \?\? undefined,\s*nodeId,\s*agent,\s*running,\s*projectName,\s*sessionName/);
  assert.match(headerMenu, /disabled=\{!sessionKey\}/);
  assert.match(headerMenu, /title=\{identityCopied \? t\("sessionHealth\.copied"\) : t\("sessionHealth\.copyIdentity"\)\}/);
  assert.match(headerMenu, /aria-label=\{identityCopied \?/);
  // 按钮钉在菜单容器右上角：绝对定位 + top/right 8px，而不是标题行右侧。
  assert.match(headerMenu, /position: "absolute",\s*top: 8,\s*right: 8,/);
  // 纯图标：文案只出现在 title/aria-label，按钮内不渲染文字。
  assert.equal((headerMenu.match(/sessionHealth\.copyIdentity/g) ?? []).length, 2);
  assert.doesNotMatch(headerMenu, />\s*\{t\("sessionHealth\.(copied|copyIdentity)"\)\}\s*</);
  assert.match(hook, /if \(!detail\?\.sessionKey\) return;/);
});