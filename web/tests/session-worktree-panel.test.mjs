import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

// 会话标题栏「工作区」按钮 + 面板的接线契约。
// 钉结构：按钮在对话历史（clock）左侧；面板 portal 到 body；视图不直接 import services；
// 动作走 /api/sessions/{key}/worktree；文案双语齐备。

test("session-worktree-panel", async () => {
  const header = readFileSync(new URL("../src/components/session/SessionViewerHeader.tsx", import.meta.url), "utf8");
  const viewer = readFileSync(new URL("../src/components/session/SessionViewer.tsx", import.meta.url), "utf8");
  const types = readFileSync(new URL("../src/components/session/sessionViewerTypes.ts", import.meta.url), "utf8");
  const button = readFileSync(new URL("../src/components/session/SessionWorktreeButton.tsx", import.meta.url), "utf8");
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const sessionView = readFileSync(new URL("../src/app/useAppSessionView.tsx", import.meta.url), "utf8");
  const api = readFileSync(new URL("../src/services/session/sessionWorktreeApi.ts", import.meta.url), "utf8");
  const zh = readFileSync(new URL("../src/i18n/locales/zh-CN-sessions.ts", import.meta.url), "utf8");
  const en = readFileSync(new URL("../src/i18n/locales/en-US-sessions.ts", import.meta.url), "utf8");
  const hook = readFileSync(new URL("../src/hooks/useSessionWorktree.ts", import.meta.url), "utf8");

  // 按钮在 history 之前（历史左侧），再是 ⋯。顺序即位置。
  const wtIndex = header.indexOf("<SessionWorktreeButton");
  const historyIndex = header.indexOf("<SessionHistoryMenu");
  assert.ok(wtIndex > 0 && historyIndex > 0 && wtIndex < historyIndex, "工作区按钮必须在对话历史左侧");

  // 会话标题栏只在主面板渲染，且透传 headerWorktree
  assert.ok(viewer.includes("headerWorktree = null"));
  assert.ok(viewer.includes("worktree={headerWorktree}"));
  assert.ok(types.includes("headerWorktree?: Record<string, unknown> | null;"));
  assert.ok(sessionView.includes("headerWorktree={headerWorktree}"));

  // 按钮用工作树图标；面板是模态，必须 portal 到 body（主区 contain: paint 会给 fixed 建包含块）
  assert.ok(button.includes("WorktreeIcon"));
  assert.ok(panel.includes("createPortal("));
  assert.ok(panel.includes("document.body"));
  assert.ok(panel.includes("PanelShell"));

  // 视图只调 hook，不直接 import 数据 services（弹窗服务除外，项目要求用应用内弹窗）。
  assert.ok(!panel.includes("services/session/"), "面板不许直接 import 会话数据 services");
  assert.ok(!panel.includes("services/git/"), "面板不许直接 import git 数据 services");
  assert.ok(!button.includes("services/"), "按钮不许直接 import services");
  assert.ok(panel.includes("useSessionWorktree"));

  // 外部 repoint 只会经 WS session.meta.updated 推进快照里的 work_dir（另一个客户端 /
  // 看板）。面板打开期间必须把新值喂给 hook，并在变化时合并 + 整份重拉，
  // 否则面板会一直显示打开时的旧快照。
  assert.ok(sessionView.includes("workDir: selectedSessionSnapshot.work_dir"));
  assert.ok(panel.includes("workDir: control.workDir"), "面板必须把快照 work_dir 传给 hook");
  assert.ok(hook.includes("workDir?: string"), "hook 必须接收 work_dir");
  assert.ok(hook.includes("mergeWorkDirIntoState"), "work_dir 变化必须合并进当前快照");
  assert.ok(hook.includes("void reload()"), "work_dir 变化必须触发整份重拉");

  // 四类动作都走同一个端点
  assert.ok(api.includes("/worktree"));
  assert.ok(api.includes('action: "create" | "repoint" | "close" | "merge"'));
  for (const action of ["create", "repoint", "close", "merge"]) {
    assert.ok(panel.includes(`action: "${action}"`), `面板缺少 ${action} 动作`);
  }

  // 文案双语齐备
  for (const key of [
    "sessionWorktree.button",
    "sessionWorktree.title",
    "sessionWorktree.currentCwd",
    "sessionWorktree.create",
    "sessionWorktree.enter",
    "sessionWorktree.merge",
    "sessionWorktree.close",
    "sessionWorktree.emptyList",
    "sessionWorktree.runningBlocked",
    "sessionWorktree.noBinding",
    "sessionWorktree.notGit",
  ]) {
    assert.ok(zh.includes('"' + key + '"'), `zh-CN missing ${key}`);
    assert.ok(en.includes('"' + key + '"'), `en-US missing ${key}`);
  }
});