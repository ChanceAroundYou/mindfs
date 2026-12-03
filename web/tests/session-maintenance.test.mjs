import assert from "node:assert/strict";
import { test } from "vitest";
import { rawReadFileSync } from "./source-map.mjs";
import {
  agentDisplayName,
  filterHealthRows,
  focusHealthRow,
  formatMaintenanceBytes,
  groupMaintenanceEntries,
  groupRuntimeIssues,
  maintenanceCanRescue,
  maintenanceCapabilities,
  maintenanceCapabilityKeys,
  maintenanceGroupKey,
  maintenanceNeedsAttention,
  maintenanceReadings,
  maintenanceReclaim,
  maintenanceStatus,
  mergeHealthRows,
  runtimeIssueClassLabel,
  sortHealthRows,
  sumRescuePreviews,
  summarizeMaintenance,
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

test("诊断分组：一个问题只落一组，优先级 error > runtime > images > clean", () => {
  assert.equal(maintenanceGroupKey(entry({ error: "broken" })), "attention");
  assert.equal(maintenanceGroupKey(entry({ unsupported: "codex rollout" })), "attention");
  assert.equal(maintenanceGroupKey(entry({ runtime_missing: true, image_bytes: 500 })), "runtime");
  assert.equal(maintenanceGroupKey(entry({ image_bytes: 500 })), "images");
  assert.equal(maintenanceGroupKey(entry({})), "clean");

  const groups = groupMaintenanceEntries({
    scanned: 5,
    sessions: [
      entry({ session_key: "clean" }),
      entry({ session_key: "img", image_bytes: 100 }),
      entry({ session_key: "gone", runtime_missing: true }),
      entry({ session_key: "bad", error: "oops", image_bytes: 100 }),
    ],
  });
  assert.deepEqual(groups.map((group) => group.key), ["attention", "images", "runtime", "clean"]);
  assert.deepEqual(groups[0].entries.map((item) => item.session_key), ["bad"]);
  assert.deepEqual(groupMaintenanceEntries(null), []);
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
  assert.deepEqual(maintenanceCapabilityKeys(entry({ image_bytes: 10 }), true), [
    "sessionMaintenance.cap.diagnose",
    "sessionMaintenance.cap.cleanImages",
    "sessionMaintenance.cap.purgeEmpty",
    "sessionMaintenance.cap.repoint",
  ]);
  assert.ok(!maintenanceCapabilityKeys(entry({}), false).includes("sessionMaintenance.cap.repoint"));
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

test("运行时问题按类别分组，class 文案有兜底且项目顺序稳定", () => {
  const issues = [
    { session_key: "z", agent: "codex", path: "/p", class: "workdir-missing", root_id: "b" },
    { session_key: "a", agent: "claude", path: "/p", class: "worktree-missing", root_id: "a" },
    { session_key: "m", agent: "claude", path: "/p", class: "worktree-missing", root_id: "b" },
  ];
  const groups = groupRuntimeIssues(issues);
  assert.deepEqual(groups.map((group) => group.className), ["workdir-missing", "worktree-missing"]);
  assert.deepEqual(groups[1].rootIds, ["a", "b"]);
  assert.deepEqual(groups[1].issues.map((issue) => issue.session_key), ["a", "m"]);
  assert.equal(runtimeIssueClassLabel("worktree-missing"), "sessionHealth.class.worktree-missing");
  assert.equal(runtimeIssueClassLabel("unknown"), "sessionHealth.class.other");
});

test("HTTP 封装钉住端点与破坏性动作的双保险", () => {
  for (const endpoint of [
    "/api/sessions/maintenance/diagnose",
    "/api/sessions/maintenance/locks/clean",
    "/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/images/clean",
    "/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/purge",
    "/api/sessions/runtime-issues",
    "/api/sessions/runtime-issues/sweep",
  ]) {
    assert.ok(service.includes(endpoint), `service 缺少 ${endpoint}`);
  }
  assert.ok(service.includes("{ confirm: true }"), "purge 必须 confirm:true");
  assert.ok(service.includes("{ apply: true }"), "sweep 必须显式 apply:true");
  assert.ok(service.includes("root_id: rootId"), "写请求必须带 root_id");
  assert.match(service, /encodeURIComponent\(sessionKey\)/);
});

test("三层拆分：视图只经 hook，事件名由 shared 唯一定义", () => {
  for (const panel of [sessionPanel, healthPanel, fileMenu]) {
    assert.ok(!/from ["'][^"']*services\//.test(panel), "view 不许 import services");
  }
  assert.match(sessionPanel, /useSessionMaintenance\(\{ mode: "session" \}\)/);
  assert.match(healthPanel, /useSessionMaintenance\(\{ mode: "health", rootIds \}\)/);
  assert.match(hook, /from ["']\.\.\/services\/session\/sessionMaintenanceApi["']/);
  assert.match(hook, /addEventListener\(\s*SESSION_MAINTENANCE_EVENT/);
  assert.match(hook, /addEventListener\(\s*SESSION_HEALTH_EVENT/);
  assert.match(sessionPanel, /new CustomEvent\(\s*SESSION_MAINTENANCE_EVENT/);
  assert.match(headerMenu, /new CustomEvent\(\s*SESSION_HEALTH_EVENT/);
  assert.doesNotMatch(fileMenu, /SESSION_HEALTH_EVENT/, "会话体检入口已迁到会话标题栏 ⋯ 菜单");
  assert.match(appRoot, /<SessionHealthPanel rootIds=\{managedRootIds\} \/>/);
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

test("体检摘要只统计需要处理的会话，不把全量会话铺成清单", () => {
  const report = {
    scanned: 3,
    sessions: [
      entry({ session_key: "a", root_id: "r", image_bytes: 10 }),
      entry({ session_key: "b", root_id: "r", attachment_bytes: 20 }),
      entry({ session_key: "c", root_id: "r" }),
    ],
  };
  const summary = summarizeMaintenance(report);
  assert.deepEqual(summary, {
    scanned: 3,
    actionable: 2,
    imageSessions: 1,
    attachmentSessions: 1,
    runtimeMissing: 0,
    attention: 0,
    clean: 1,
  });
  assert.equal(maintenanceNeedsAttention(report.sessions[2]), false);
});

test("同一会话的运行时问题与诊断结果合并成一行，清洁会话不出现在体检列表", () => {
  const report = {
    scanned: 2,
    sessions: [
      entry({ session_key: "s1", root_id: "r1", session_name: "Named", project_name: "Project", image_bytes: 10 }),
      entry({ session_key: "s2", root_id: "r1" }),
    ],
  };
  const issues = [
    { session_key: "s1", agent: "codex", path: "/gone", class: "workdir-missing", root_id: "r1" },
    { session_key: "s3", agent: "claude", path: "/gone", class: "worktree-missing", root_id: "r1", session_name: "Lonely" },
  ];
  const rows = mergeHealthRows(report, issues);
  assert.equal(rows.length, 2, "s2 is clean and must be omitted; s1 must appear once");
  const merged = rows.find((row) => row.sessionKey === "s1");
  assert.ok(merged?.entry && merged.issue, "runtime issue and diagnosis must share one row");
  assert.equal(merged?.sessionName, "Named");
  assert.equal(rows.find((row) => row.sessionKey === "s3")?.issue?.class, "worktree-missing");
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
  assert.match(healthPanel, /mergeHealthRows/);
  assert.match(service, /maintenance\/rescue\/preview/);
  assert.match(service, /maintenance\/restore/);
  assert.match(hook, /previewSessionRescue/);
});

test("体检首屏聚焦当前会话：清洁会话也能取到，其他行不再混进首屏", () => {
  const report = {
    scanned: 3,
    sessions: [
      entry({ session_key: "clean-current", root_id: "r1", session_name: "Current" }),
      entry({ session_key: "other", root_id: "r1", image_bytes: 10, modified_at: 1000 }),
    ],
  };
  const focus = focusHealthRow(report, [], { sessionKey: "clean-current", rootId: "r1" });
  assert.ok(focus, "clean current session must still be shown");
  assert.equal(focus.sessionName, "Current");
  assert.equal(focusHealthRow(report, [], null), null);
  assert.equal(focusHealthRow(report, [], { sessionKey: "missing" }), null);
});

test("其他会话默认按最近写入排序，并可切到问题优先/按项目", () => {
  const report = {
    scanned: 4,
    sessions: [
      entry({ session_key: "old", root_id: "r", image_bytes: 1, modified_at: 100, project_name: "b" }),
      entry({ session_key: "new", root_id: "r", image_bytes: 1, modified_at: 300, project_name: "a" }),
      entry({ session_key: "err", root_id: "r", error: "boom", modified_at: 50, project_name: "c" }),
    ],
  };
  const rows = mergeHealthRows(report, []);
  assert.deepEqual(sortHealthRows(rows, "recent").map((row) => row.sessionKey), ["new", "old", "err"]);
  assert.deepEqual(sortHealthRows(rows, "severity").map((row) => row.sessionKey), ["err", "new", "old"]);
  assert.deepEqual(sortHealthRows(rows, "project").map((row) => row.projectName), ["a", "b", "c"]);
});

test("筛选只按负载类型收窄，不改变行身份", () => {
  const rows = [
    mergeHealthRows({ scanned: 1, sessions: [entry({ session_key: "img", image_bytes: 10 })] }, [])[0],
    mergeHealthRows({ scanned: 1, sessions: [entry({ session_key: "att", attachment_bytes: 20 })] }, [])[0],
    mergeHealthRows({ scanned: 1, sessions: [entry({ session_key: "rt", runtime_missing: true })] }, [])[0],
  ];
  assert.deepEqual(filterHealthRows(rows, "all").map((row) => row.sessionKey), ["img", "att", "rt"]);
  assert.deepEqual(filterHealthRows(rows, "images").map((row) => row.sessionKey), ["img"]);
  assert.deepEqual(filterHealthRows(rows, "attachments").map((row) => row.sessionKey), ["att"]);
  assert.deepEqual(filterHealthRows(rows, "runtime").map((row) => row.sessionKey), ["rt"]);
});

test("体检事件携带当前会话身份，复制入口是右上角图标按钮", () => {
  assert.match(headerMenu, /new CustomEvent\(SESSION_HEALTH_EVENT,\s*\{[\s\S]*detail:/);
  assert.match(headerMenu, /sessionKey,\s*rootId: rootId \?\? undefined,\s*nodeId,\s*agent,\s*running,\s*projectName,\s*sessionName/);
  assert.match(headerMenu, /title=\{identityCopied \? t\("sessionHealth\.copied"\) : t\("sessionHealth\.copyIdentity"\)\}/);
  assert.match(headerMenu, /aria-label=\{identityCopied \?/);
  assert.doesNotMatch(headerMenu, /justifyContent: "center", marginTop: 2/);
  assert.match(hook, /detail\?\.sessionKey \? detail : null/);
  assert.match(healthPanel, /focusHealthRow/);
});
