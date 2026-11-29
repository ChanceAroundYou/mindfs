import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";
import {
  otherWorktreeOwners,
  worktreeHint,
  worktreeStatuses,
} from "../src/components/session/sessionWorktreeView.ts";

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

// 每个 worktree 都必须至少有一枚状态胶囊，不能只有部分条目长得像“有状态”。
// 语义分色：当前/已合并/未合并/冲突/有改动/占用/任务占用各有固定色组。
test("worktreeStatuses 覆盖每个条目且按语义分色", () => {
  const self = { session_key: "self", name: "self" };
  const another = { session_key: "other", name: "Bob" };

  const merged = worktreeStatuses({ branch: "feat-a", merged: true, owners: [self] }, "self");
  assert.deepEqual(merged.map((status) => status.key), ["merged"]);
  assert.equal(merged[0].tone, "success");

  const all = worktreeStatuses(
    {
      branch: "feat-b",
      current_cwd: true,
      dirty: true,
      blocked_reason: "合并会冲突：a.ts",
      owners: [self, another],
      owned_by_task: true,
    },
    "self",
  );
  assert.deepEqual(all.map((status) => status.key), ["current", "conflict", "dirty", "occupied", "task"]);
  assert.equal(all[0].tone, "info");
  assert.equal(all[1].tone, "danger");
  assert.equal(all[2].tone, "warning");
  assert.equal(all[3].tone, "ownership");
  assert.equal(all[3].params.names, "Bob");
  assert.equal(all[4].tone, "ownership");

  // 已合并优先于“可合并性”判定：已经进主线的工作区不该再报冲突。
  const mergedWithBlock = worktreeStatuses({ branch: "feat-c", merged: true, blocked_reason: "冲突" }, "self");
  assert.deepEqual(mergedWithBlock.map((status) => status.key), ["merged"]);

  // 每个条目至少一枚：干净未合并 → 未合并；detached → detached。
  assert.deepEqual(worktreeStatuses({ branch: "feat-d" }, "self").map((status) => status.key), ["unmerged"]);
  assert.deepEqual(worktreeStatuses({ branch: "" }, "self").map((status) => status.key), ["detached"]);
});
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
    "sessionWorktree.unmerged",
    "sessionWorktree.conflict",
    "sessionWorktree.occupied",
    "sessionWorktree.task",
    "sessionWorktree.delete",
    "sessionWorktree.deleteConfirm",
    "sessionWorktree.deletePrompt",
  ]) {
    assert.ok(zh.includes('"' + key + '"'), `zh-CN missing ${key}`);
    assert.ok(en.includes('"' + key + '"'), `en-US missing ${key}`);
  }
});

// 截图暴露的排版 bug：PanelShell 的 body 不带内边距，面板自己不补就贴边。
// 同时占用行必须按 sessionKey 过滤掉当前会话，否则会渲染出「占用: self」这种噪声。
test("工作区面板留白与去噪", () => {
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const view = readFileSync(new URL("../src/components/session/sessionWorktreeView.ts", import.meta.url), "utf8");
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  assert.match(panel, /padding: "20px 20px 24px"/, "面板根容器必须自己给 body 补内边距");
  assert.ok(view.includes("otherWorktreeOwners("), "占用者要过滤当前会话");
  assert.ok(panel.includes("sessionKey={control.sessionKey}"), "列表需要 sessionKey 才能过滤自己");
  assert.ok(!panel.includes('t("sessionWorktree.owners")') && !parts.includes('t("sessionWorktree.owners")'), "不再渲染「占用: 自己」");
});

// 新截图要求：卡片之间、卡片与容器边界都要有明确间距；状态全部落到路径下方、
// 操作按钮上方，不能一半在分支行、一半在路径下。
test("worktree 卡片间距与状态位置统一", () => {
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");

  assert.ok(parts.includes('gap: "14px"'), "worktree 卡片之间要留 14px");
  assert.ok(parts.includes('padding: "16px"'), "卡片自身内边距要 16px");
  assert.ok(panel.includes('padding: "20px 20px 24px"'), "卡片与面板边界由容器内边距保证");

  const pathIndex = parts.indexOf("{item.path}");
  const statusIndex = parts.indexOf("<WorktreeStatusPills");
  const actionIndex = parts.indexOf("onDelete(item)");
  assert.ok(pathIndex > 0, "找不到路径节点");
  assert.ok(statusIndex > pathIndex, "状态胶囊必须在路径下方");
  assert.ok(actionIndex > statusIndex, "状态胶囊必须在操作按钮上方");
  assert.ok(parts.includes("worktreeStatuses("), "状态必须由统一的 worktreeStatuses 生成");

  const branchStart = parts.indexOf("{item.branch ||");
  const branchRow = parts.slice(parts.lastIndexOf("<div", branchStart), parts.indexOf("</div>", branchStart));
  assert.ok(branchRow.includes("item.branch"), "分支行应只承载分支名");
  assert.ok(!branchRow.includes("badgeStyle"), "分支行不许再挂状态胶囊");
});

// 物理删除与「移除」不是一回事：会连分支一起删。必须两次确认（先说明后果，
// 再输入分支名），并且服务端还要校验同一个确认词。
test("物理删除走二次确认并带确认词", () => {
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  const actions = readFileSync(new URL("../src/components/session/sessionWorktreeActions.ts", import.meta.url), "utf8");

  assert.ok(parts.includes('t("sessionWorktree.delete")'), "每个条目要有物理删除按钮");
  assert.ok(panel.includes('action: "delete"'), "物理删除要走 delete 动作");
  assert.ok(panel.includes("confirmPurgeWorktree("), "物理删除必须走专用确认");
  assert.ok(panel.includes("confirm:"), "请求必须带确认词");
  assert.ok(actions.includes("confirmDialog("), "第一次确认说明后果");
  assert.ok(actions.includes("promptDialog("), "第二次确认要输入分支名");
  assert.ok(actions.includes("expected"), "确认词要与分支名/目录名比对");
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