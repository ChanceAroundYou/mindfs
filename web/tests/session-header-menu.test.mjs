import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

// 会话标题栏 ⋯ 菜单（重命名 / 维护 / 归档 / 删除）的接线契约。
// 「修改目录」已迁到工作区按钮，这里顺带钉住「菜单里不再有 repoint」。

test("session-header-menu", async () => {
  const header = readFileSync(new URL("../src/components/session/SessionViewerHeader.tsx", import.meta.url), "utf8");
  const viewer = readFileSync(new URL("../src/components/session/SessionViewer.tsx", import.meta.url), "utf8");
  const menu = readFileSync(new URL("../src/components/session/SessionHeaderMenu.tsx", import.meta.url), "utf8");
  const sessionView = readFileSync(new URL("../src/app/useAppSessionView.tsx", import.meta.url), "utf8");
  const appSession = readFileSync(new URL("../src/app/appSession.ts", import.meta.url), "utf8");
  const wsMeta = readFileSync(new URL("../src/app/realtimeWsSessionMeta.ts", import.meta.url), "utf8");
  const zh = readFileSync(new URL("../src/i18n/locales/zh-CN-sessions.ts", import.meta.url), "utf8");
  const en = readFileSync(new URL("../src/i18n/locales/en-US-sessions.ts", import.meta.url), "utf8");

  // ⋯ 在 h1 之后、ViewHeader 之内；h1 flex:1
  assert.match(header, /minWidth: 0,\s*\n\s*flex: 1,\s*\n\s*\}/);
  assert.match(header, /!editing && menu \? <SessionHeaderMenu .*onRename=[\s\S]*?<\/ViewHeader>/);

  // 只在正式 chat 面板渲染（drawer 不渲染 header）
  assert.match(viewer, /interactionMode === "drawer" \? null : \(\s*\n\s*<SessionViewerHeader[\s\S]{0,400}menu=\{headerMenu\}/);

  // 菜单项接到既有 handler
  for (const handler of ["handleRenameSession", "handleArchiveSession", "handleDeleteSession"]) {
    assert.ok(sessionView.includes(handler + "("));
  }
  assert.ok(!sessionView.includes("promptDialog"));
  assert.match(header, /<InlineEditor[\s\S]*menu.saveName\(name\)/);

  // 修改目录已迁走：菜单不许再出现 repoint / 目录选择器
  assert.ok(!menu.includes("repoint"), "⋯ 菜单不该再有 repoint");
  assert.ok(!menu.includes("SessionDirectoryPicker"), "路径选择器已迁到工作区面板");
  assert.ok(!menu.includes("services/"), "视图不许直接 import services");

  // 「会话维护」只发事件；面板由 AppRootView 挂载，菜单不碰 services
  assert.ok(menu.includes('t("sessionMaintenance.menu")'));
  assert.ok(menu.includes("SESSION_MAINTENANCE_EVENT"));
  assert.ok(sessionView.includes('sessionKey: selectedSessionSnapshot.key || selectedSessionSnapshot.session_key || ""'));

  // 「会话体检」已删：菜单只剩「会话维护」，体检事件名不再出现
  assert.ok(!menu.includes("SESSION_HEALTH_EVENT"), "会话体检入口已删除");
  assert.ok(!menu.includes("sessionHealth.menu"), "会话体检菜单项已删除");

  // 会话信息（节点 / 项目 / 会话名 / 编号 + 一键复制）还在这个菜单里
  for (const field of ["nodeLabel", "projectName", "sessionName"]) {
    assert.ok(sessionView.includes(`headerMenu${field.charAt(0).toUpperCase()}${field.slice(1)}`), `sessionView must derive ${field}`);
    assert.ok(menu.includes(`${field}?:`), `menu props must accept ${field}`);
  }
  assert.ok(menu.includes('t("sessionHealth.identity")'));
  assert.ok(menu.includes("copyText(identityText)"));
  assert.ok(menu.includes('t("sessionHealth.copyIdentity")'));

  // 旧入口（左侧文件树 ⋯）必须已经移除
  const fileOverlays = readFileSync(new URL("../src/components/file/FileTreeHeaderOverlays.tsx", import.meta.url), "utf8");
  assert.ok(!fileOverlays.includes("SESSION_HEALTH_EVENT"), "file tree 菜单不该再挂会话体检");

  // work_dir 必须穿过三处前端白名单
  assert.ok(appSession.includes("work_dir: typeof session?.work_dir === \"string\" ? session.work_dir : undefined"));
  assert.equal((wsMeta.match(/work_dir:/g) || []).length, 2);

  // 文案双语齐备
  for (const key of ["session.dirPicker.placeholder", "session.dirPicker.loadFailed", "session.dirPicker.confirm", "session.dirPicker.moving", "session.dirPicker.failed", "sessionMaintenance.menu"]) {
    assert.ok(zh.includes('"' + key + '"'), `zh-CN missing ${key}`);
    assert.ok(en.includes('"' + key + '"'), `en-US missing ${key}`);
  }
  // 迁移后没有消费方的旧键必须清掉，否则下一轮会误以为还在用。
  for (const dead of ["session.changeDir", "session.changeDirRunning", "session.changeDirNoRoot"]) {
    assert.ok(!zh.includes('"' + dead + '"'), `zh-CN 还留着没人用的 ${dead}`);
    assert.ok(!en.includes('"' + dead + '"'), `en-US 还留着没人用的 ${dead}`);
  }
});

test("archived sessions do not expose scheduled wake", () => {
  const menu = readFileSync(new URL("../src/components/session/SessionHeaderMenu.tsx", import.meta.url), "utf8");
  assert.match(menu, /!archived && rootId && sessionKey && <SessionWakeMenu/);
});
