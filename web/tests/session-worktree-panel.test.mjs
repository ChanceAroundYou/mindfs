import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";
import { otherWorktreeOwners, worktreeHint } from "../src/components/session/sessionWorktreeView.ts";

// 面板只报已经拿到的状态：加载中 state 还是 null，此时不能说「会话还没启动」——
// 那句提示是假的，而且下一秒就消失。运行中优先说停止，其他不可切换原因靠后。
test("worktreeHint 不把加载中当阻塞", () => {
  assert.equal(worktreeHint(null, false), null);
  assert.equal(worktreeHint({ repo_ok: true, can_repoint: true }, true), "running");
  assert.equal(worktreeHint({ repo_ok: false, can_repoint: true }, false), "notGit");
  assert.equal(worktreeHint({ repo_ok: true, can_repoint: false }, false), "noBinding");
  assert.equal(worktreeHint({ repo_ok: true, can_repoint: true }, false), null);
});

// 当前会话自己出现在占用者列表里是纯噪声：面板顶部已经写着「当前」。
test("otherWorktreeOwners 过滤当前会话", () => {
  const owners = [
    { session_key: "self", name: "self" },
    { session_key: "other", name: "另一个会话" },
  ];
  assert.deepEqual(otherWorktreeOwners(owners, "self"), [{ session_key: "other", name: "另一个会话" }]);
  assert.deepEqual(otherWorktreeOwners(undefined, "self"), []);
  assert.deepEqual(otherWorktreeOwners([{ session_key: "self", name: "self" }], "self"), []);
});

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

// 截图暴露的排版 bug：PanelShell 的 body 不带内边距，面板自己不补就贴边。
// 同时占用行必须按 sessionKey 过滤掉当前会话，否则会渲染出「占用: self」这种噪声。
test("工作区面板留白与去噪", () => {
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  assert.match(panel, /padding: "18px 20px 22px"/, "面板根容器必须自己给 body 补内边距");
  assert.ok(parts.includes("otherWorktreeOwners("), "占用者要过滤当前会话");
  assert.ok(panel.includes("sessionKey={control.sessionKey}"), "列表需要 sessionKey 才能过滤自己");
  assert.ok(!panel.includes('t("sessionWorktree.owners")') && !parts.includes('t("sessionWorktree.owners")'), "不再渲染「占用: 自己」");
});

// worktree 图标是一棵连通的分支树：右上节点 (18,6) 经弧线连到底部节点 (6,18)。
// 旧图标第三个圆停在 (18,9)，弧线却从 (16,12) 拐走，视觉上就是一根断树杈。
test("WorktreeIcon 的分支两端都落在节点上", () => {
  const icons = readFileSync(new URL("../src/components/task/WorkflowNodeIcons.tsx", import.meta.url), "utf8");
  const block = icons.match(/export function WorktreeIcon[\s\S]*?\n}\n/)?.[0];
  assert.ok(block, "找不到 WorktreeIcon");
  assert.ok(block.includes('cx="18" cy="6" r="3"'), "右上节点要在 (18,6)");
  assert.ok(block.includes('cx="6" cy="18" r="3"'), "底部节点要在 (6,18)");
  assert.ok(
    block.includes('d="M18 9a9 9 0 0 1-9 9"'),
    "分支弧必须从右上节点底端连到底部节点右侧，不能悬空",
  );
});