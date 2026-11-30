import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";
import {
  otherWorktreeOwners,
  sortWorktreeItems,
  worktreeHint,
  worktreeMergeMode,
  worktreeOccupancy,
  worktreePathSegments,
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

// 状态胶囊只保留两个正交维度：分支态一枚、占用一枚。当前目录靠边框高亮，
// 有改动并进分支态文本，不再各占一枚；占用胶囊不携带具体占用者。
test("worktreeStatuses 只用分支态与占用两枚正交胶囊", () => {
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
  assert.deepEqual(all.map((status) => status.key), ["conflict", "occupied"]);
  assert.equal(all.length, 2, "最多两枚胶囊");
  assert.equal(all[0].tone, "danger");
  assert.equal(all[0].dirty, true, "有改动并进分支态，不再单独成枚");
  assert.equal(all[1].tone, "ownership");
  assert.equal(all[1].params, undefined, "占用胶囊不得内联具体占用者");

  // 已合并优先于“可合并性”判定：已经进主线的工作区不该再报冲突。
  const mergedWithBlock = worktreeStatuses({ branch: "feat-c", merged: true, blocked_reason: "冲突" }, "self");
  assert.deepEqual(mergedWithBlock.map((status) => status.key), ["merged"]);

  // 每个条目至少一枚分支态：干净未合并 → 未合并；detached → detached。
  assert.deepEqual(worktreeStatuses({ branch: "feat-d" }, "self").map((status) => status.key), ["unmerged"]);
  assert.deepEqual(worktreeStatuses({ branch: "" }, "self").map((status) => status.key), ["detached"]);

  // 主分支也是分支态；当前目录不额外叠「当前」胶囊。
  assert.deepEqual(worktreeStatuses({ branch: "main", is_main: true }, "self").map((status) => status.key), ["main"]);
  assert.deepEqual(
    worktreeStatuses({ branch: "main", is_main: true, current_cwd: true }, "self").map((status) => status.key),
    ["main"],
  );

  // 具体占用者只在点开详情时给出：当前会话自己不算占用者。
  const occupancy = worktreeOccupancy({ owners: [self, another], owned_by_task: true }, "self");
  assert.deepEqual(occupancy?.owners.map((owner) => owner.name), ["Bob"]);
  assert.equal(occupancy?.taskOwned, true);
  assert.equal(worktreeOccupancy({ owners: [self] }, "self"), null);
});

// 紫色占用胶囊只表达「有人占用」；具体是谁放进点击后的详情，避免胶囊被长标题撑爆。
test("占用胶囊可点开详情且不内联占用者", () => {
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  const view = readFileSync(new URL("../src/components/session/sessionWorktreeView.ts", import.meta.url), "utf8");
  const actions = readFileSync(new URL("../src/components/session/sessionWorktreeActions.ts", import.meta.url), "utf8");

  assert.ok(view.includes("export function worktreeOccupancy"), "占用详情要由可单测的纯函数给出");
  assert.ok(parts.includes("worktreeOccupancy("), "胶囊要用占用详情判断是否出现");
  assert.ok(actions.includes("alertDialog("), "点击占用胶囊要打开详情");
  assert.ok(parts.includes('onClick={() => showWorktreeOccupancy('), "占用胶囊必须是可点击按钮");
  assert.ok(!parts.includes('t("sessionWorktree.occupied",'), "占用胶囊不得内联具体占用者");
  assert.ok(!parts.includes("params.names"), "状态胶囊不承载占用者名字");
});

// 列表顺序是用户扫一眼就能看懂的状态：主分支永远第一，当前所在工作树第二，
// 其余按最后活跃时间倒序；时间缺失的排到最后，再按路径稳定排序。
test("sortWorktreeItems 主分支第一、当前第二、其余按最后活跃倒序", () => {
  const items = [
    { path: "/wt/old", is_main: false, current_cwd: false, last_active_at: "2026-11-01T00:00:00Z" },
    { path: "/main", is_main: true, current_cwd: false, last_active_at: "2020-01-01T00:00:00Z" },
    { path: "/wt/current", is_main: false, current_cwd: true, last_active_at: "2026-11-02T00:00:00Z" },
    { path: "/wt/new", is_main: false, current_cwd: false, last_active_at: "2026-11-05T00:00:00Z" },
    { path: "/wt/unknown", is_main: false, current_cwd: false },
  ];
  assert.deepEqual(
    sortWorktreeItems(items).map((item) => item.path),
    ["/main", "/wt/current", "/wt/new", "/wt/old", "/wt/unknown"],
  );
  // 不改原数组：排序是纯展示规则。
  assert.equal(items[0].path, "/wt/old");
});

// 会话目录要显示成输入框式的逐级面包屑：每段都带自己的累计路径，
// Windows 盘符和 POSIX 根目录都要正确，末尾多余斜杠不能制造空段。
test("worktreePathSegments 把绝对路径拆成可逐级选择的面包屑", () => {
  assert.deepEqual(worktreePathSegments("/home/ubuntu/projects/folder"), [
    { label: "home", path: "/home" },
    { label: "ubuntu", path: "/home/ubuntu" },
    { label: "projects", path: "/home/ubuntu/projects" },
    { label: "folder", path: "/home/ubuntu/projects/folder" },
  ]);
  assert.deepEqual(worktreePathSegments("/home/ubuntu/"), [
    { label: "home", path: "/home" },
    { label: "ubuntu", path: "/home/ubuntu" },
  ]);
  assert.deepEqual(worktreePathSegments("/"), [{ label: "/", path: "/" }]);
  assert.deepEqual(worktreePathSegments("C:\\Users\\ubuntu\\folder"), [
    { label: "C:\\", path: "C:\\" },
    { label: "Users", path: "C:\\Users" },
    { label: "ubuntu", path: "C:\\Users\\ubuntu" },
    { label: "folder", path: "C:\\Users\\ubuntu\\folder" },
  ]);
  assert.deepEqual(worktreePathSegments(""), []);
});

// 冲突时「合入主分支」仍可点：它不再是直接 merge，而是转成让 agent 逐 hunk 解冲突的 prompt。
test("worktreeMergeMode 区分直接合并、冲突待解与不可合并", () => {
  assert.equal(worktreeMergeMode({ branch: "feat", mergeable: true }), "clean");
  assert.equal(worktreeMergeMode({ branch: "feat", blocked_reason: "合并会冲突：a.ts" }), "conflict");
  assert.equal(worktreeMergeMode({ branch: "feat" }), "unavailable");
  assert.equal(worktreeMergeMode({}), "unavailable");
});
// 钉结构：按钮在对话历史（clock）左侧；面板 portal 到 body；视图不直接 import services；
// 动作走 /api/sessions/{key}/worktree；文案双语齐备。

test("session-worktree-panel", async () => {
  const header = readFileSync(new URL("../src/components/session/SessionViewerHeader.tsx", import.meta.url), "utf8");
  const viewer = readFileSync(new URL("../src/components/session/SessionViewer.tsx", import.meta.url), "utf8");
  const types = readFileSync(new URL("../src/components/session/sessionViewerTypes.ts", import.meta.url), "utf8");
  const button = readFileSync(new URL("../src/components/session/SessionWorktreeButton.tsx", import.meta.url), "utf8");
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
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

  // 面板只保留 create / repoint / merge / delete 四条路径；「移除但不删目录」已从 UI 下线。
  assert.ok(api.includes("/worktree"));
  assert.ok(api.includes('action: "create" | "repoint" | "close" | "merge" | "delete"'));
  for (const action of ["create", "repoint", "merge", "delete"]) {
    assert.ok(panel.includes(`action: "${action}"`), `面板缺少 ${action} 动作`);
  }
  assert.ok(!panel.includes('action: "close"'), "面板不再提供「移除」");
  assert.ok(!parts.includes('t("sessionWorktree.close")'), "列表不再渲染「移除」");

  // 文案双语齐备
  for (const key of [
    "sessionWorktree.button",
    "sessionWorktree.title",
    "sessionWorktree.currentCwd",
    "sessionWorktree.worktreesSection",
    "sessionWorktree.create",
    "sessionWorktree.enter",
    "sessionWorktree.merge",
    "sessionWorktree.mainBranch",
    "sessionWorktree.emptyList",
    "sessionWorktree.runningBlocked",
    "sessionWorktree.noBinding",
    "sessionWorktree.notGit",
    "sessionWorktree.unmerged",
    "sessionWorktree.conflict",
    "sessionWorktree.detached",
    "sessionWorktree.detachedHint",
    "sessionWorktree.mergeConflictPrompt",
    "sessionWorktree.occupied",
    "sessionWorktree.occupiedDetail",
    "sessionWorktree.occupiedDetailSessions",
    "sessionWorktree.occupiedDetailTask",
    "sessionWorktree.delete",
    "sessionWorktree.deleteConfirm",
    "sessionWorktree.deletePrompt",
  ]) {
    assert.ok(zh.includes('"' + key + '"'), `zh-CN missing ${key}`);
    assert.ok(en.includes('"' + key + '"'), `en-US missing ${key}`);
  }
  // 面板与按钮都改名「目录管理」，中英同步。
  assert.ok(zh.includes('"sessionWorktree.title": "目录管理"'), "中文面板标题应为目录管理");
  assert.ok(zh.includes('"sessionWorktree.button": "目录管理"'), "中文按钮标题应为目录管理");
  assert.ok(en.includes('"sessionWorktree.title": "Directory management"'), "英文面板标题应为 Directory management");
  assert.ok(en.includes('"sessionWorktree.button": "Directory management"'), "英文按钮标题应为 Directory management");
  // 占用胶囊只写状态，不把占用者名字塞进胶囊；详情由点击打开。
  assert.ok(zh.includes('"sessionWorktree.occupied": "占用"'), "中文占用胶囊只写「占用」");
  assert.ok(en.includes('"sessionWorktree.occupied": "Occupied"'), "英文占用胶囊只写 Occupied");
});

// 截图暴露的排版 bug：左右留白过大，滚动条还占布局宽度。
// 面板改成紧凑内边距 + PanelShell 浮动滚动条；占用行仍要过滤当前会话。
test("工作区面板留白、浮动滚动条与去噪", () => {
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const shell = readFileSync(new URL("../src/components/shell/PanelShell.tsx", import.meta.url), "utf8");
  const view = readFileSync(new URL("../src/components/session/sessionWorktreeView.ts", import.meta.url), "utf8");
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  assert.match(panel, /padding: "12px 10px 20px"/, "面板左右内边距要收窄");
  assert.ok(!panel.includes('padding: "20px 20px 24px"'), "旧的宽留白要移除");
  assert.ok(panel.includes("floatingScroll"), "面板要启用浮动滚动条");
  assert.ok(shell.includes("FloatingScroll"), "PanelShell 要支持浮动滚动条");
  assert.ok(view.includes("otherWorktreeOwners("), "占用者要过滤当前会话");
  assert.ok(panel.includes("sessionKey={control.sessionKey}"), "列表需要 sessionKey 才能过滤自己");
  assert.ok(!panel.includes('t("sessionWorktree.owners")') && !parts.includes('t("sessionWorktree.owners")'), "不再渲染「占用: 自己」");
});

// 面板分两段：顶部「会话目录」直接展示（无卡片框），点路径开切换窗口；
// 底部「工作树」标题右侧是加号，列表含主分支并按规则排序。
test("目录管理面板分成会话目录与工作树两段", () => {
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  const view = readFileSync(new URL("../src/components/session/sessionWorktreeView.ts", import.meta.url), "utf8");

  // 两段加粗标题
  assert.ok(panel.includes('t("sessionWorktree.currentCwd")'), "上段标题用「会话目录」");
  assert.ok(panel.includes('t("sessionWorktree.worktreesSection")'), "下段标题用「工作树」");
  assert.ok(panel.includes("fontWeight: 600") || panel.includes("fontWeight: \"600\""), "章节标题要加粗");

  // 会话目录不再有卡片框或工作树形态的胶囊，路径本身可点
  const currentCwd = parts.slice(parts.indexOf("export function CurrentCwd"), parts.indexOf("export function WorktreeList"));
  assert.ok(!currentCwd.includes('border: "1px solid var(--menu-border)"'), "会话目录不要再套卡片边框");
  assert.ok(!currentCwd.includes("badgeStyle"), "会话目录不要再渲染工作树形态的胶囊");
  assert.ok(!currentCwd.includes("worktreeBadge") && !currentCwd.includes("mainCheckout"), "会话目录只展示路径与目录信息");
  assert.ok(currentCwd.includes("onSegment"), "点击路径/面包屑要打开切换窗口");
  assert.ok(!panel.includes('t("sessionWorktree.switchDir")'), "不再保留独立的切换目录按钮");
  assert.ok(!panel.includes("worktreeLabel") && !panel.includes("isWorktree="), "会话目录不再接收工作树徽标文案");

  // 工作树段：右侧加号 + 明确的按钮，不压成一行文字链接
  assert.ok(panel.includes("sessionWorktree.create") && panel.includes("+"), "新建入口是加号");
  assert.ok(parts.includes("sortWorktreeItems("), "列表必须走统一排序");
  assert.ok(view.includes("export function sortWorktreeItems"), "排序规则要可单测");
  assert.ok(!parts.includes("items.filter((item) => !item.is_main)"), "主分支也要列入列表");
  assert.ok(parts.includes('t("sessionWorktree.enter")'), "保留「切换」");
  assert.ok(parts.includes('t("sessionWorktree.merge")'), "保留「合入主分支」");
  assert.ok(parts.includes('t("sessionWorktree.delete")'), "保留「删除」");
  assert.ok(parts.includes("actionButtonStyle("), "操作要渲染成明确按钮");
  assert.ok(!parts.includes("actionLinkStyle("), "不再用文字链接样式");
  assert.ok(!parts.includes("> / </span>"), "操作按钮之间不再插「/」分隔符");
});

// 新截图要求：卡片之间、卡片与容器边界都要有明确间距；状态全部落到路径下方、
// 操作按钮上方，不能一半在分支行、一半在路径下。
test("worktree 卡片间距与状态位置统一", () => {
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");

  assert.ok(parts.includes('gap: "8px"'), "worktree 卡片之间改为紧凑的 8px");
  assert.ok(parts.includes('padding: item.current_cwd ? "10px" : "11px"'), "卡片自身内边距缩小（当前项补偿 1px 高亮边框）");
  assert.ok(panel.includes('padding: "12px 10px 20px"'), "卡片与面板边界由容器内边距保证");

  const pathIndex = parts.indexOf("{item.path}");
  const statusIndex = parts.indexOf("<WorktreeStatusPills");
  const actionIndex = parts.indexOf("actions.map");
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

// 会话目录路径改成输入框式面包屑：每段是按钮且带累计路径，点击后原地向下展开目录下拉。
test("会话目录路径是面包屑入口并就地展开目录下拉", () => {
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const picker = readFileSync(new URL("../src/components/session/SessionDirectoryPicker.tsx", import.meta.url), "utf8");
  const view = readFileSync(new URL("../src/components/session/sessionWorktreeView.ts", import.meta.url), "utf8");
  const currentCwd = parts.slice(parts.indexOf("export function CurrentCwd"), parts.indexOf("export function WorktreeList"));

  assert.ok(view.includes("export function worktreePathSegments"), "面包屑拆段规则要可单测");
  assert.ok(currentCwd.includes("worktreePathSegments("), "当前路径要拆成面包屑段");
  assert.ok(currentCwd.includes("onSegment(segment.path)"), "点击某段要从该级目录开始选");
  assert.ok(currentCwd.includes("border:"), "面包屑外层要有输入框边框");
  assert.ok(currentCwd.includes("&gt;") || currentCwd.includes('">"'), "段间要有 > 分隔符");
  assert.ok(panel.includes("onSegment={(path) =>"), "面板按点击的层级设置下拉默认路径");
  assert.ok(panel.includes("anchorRect={pickAnchor}"), "下拉必须锚定在面包屑下方");
  assert.ok(picker.includes("createPortal(") && picker.includes("document.body"), "下拉要 portal 出滚动容器");
  assert.ok(picker.includes("anchorRect.bottom"), "下拉顶部要贴着面包屑底边");
});

// 冲突工作区的合入按钮不能被禁用；点击改为向会话 agent 发送项目 skill 里的逐 hunk 解冲突提示。
test("冲突工作树可点合入并发送逐 hunk 解冲突 prompt", () => {
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const actions = readFileSync(new URL("../src/components/session/sessionWorktreeActions.ts", import.meta.url), "utf8");
  const zh = readFileSync(new URL("../src/i18n/locales/zh-CN-sessions.ts", import.meta.url), "utf8");
  const en = readFileSync(new URL("../src/i18n/locales/en-US-sessions.ts", import.meta.url), "utf8");

  assert.ok(parts.includes("worktreeMergeMode("), "合入按钮要按冲突状态分流");
  assert.ok(parts.includes('mergeMode !== "conflict"'), "冲突项不得因 mergeable=false 被禁用");
  assert.ok(panel.includes("mergeWorktreeConflictPrompt("), "冲突时生成 skill 里的解冲突提示");
  assert.ok(panel.includes("sendWorktreePrompt("), "冲突提示要发给当前会话 agent");
  assert.ok(actions.includes("sessionService.sendMessage("), "发送路径走既有会话消息通道");
  assert.ok(actions.includes("逐 hunk") || actions.includes("hunk"), "prompt 要写清逐 hunk 定解");
  assert.ok(zh.includes('"sessionWorktree.mergeConflictPrompt"'), "中文缺解冲突提示");
  assert.ok(en.includes('"sessionWorktree.mergeConflictPrompt"'), "英文缺解冲突提示");
});

// 标题栏工作树按钮的蓝点/蓝色曾分别表示「运行中」和「work_dir 非空」；改成只表示真实 worktree。
test("工作树按钮只在真实 worktree 上显示主题色小圆点", () => {
  const button = readFileSync(new URL("../src/components/session/SessionWorktreeButton.tsx", import.meta.url), "utf8");
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const sessionView = readFileSync(new URL("../src/app/useAppSessionView.tsx", import.meta.url), "utf8");

  assert.ok(sessionView.includes("worktreeActive: selectedSessionSnapshot.worktree_active"), "按钮要拿后端确认的 worktree 判据");
  assert.ok(panel.includes("worktreeActive?: boolean"), "control 要透传 worktree 判据");
  assert.ok(button.includes("control.worktreeActive"), "按钮按真实 worktree 状态显示");
  assert.ok(button.includes("var(--accent-color)"), "小圆点用主题色");
  assert.ok(!button.includes("control.running"), "运行态不再点亮小圆点或整枚按钮");
  assert.ok(!button.includes("#2563eb") && !button.includes("rgba(37, 99, 235"), "不再使用硬编码蓝");
});

// 状态色从高饱和固定色改成语义 token：成功/冲突/占用/中性各有稳定含义，且随主题变化。
test("工作树状态胶囊使用低冲击的语义色 token", () => {
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const tones = parts.slice(parts.indexOf("const STATUS_TONES"), parts.indexOf("function statusPillStyle"));

  assert.ok(tones.includes("var(--status-ok)"), "合并成功用成功色 token");
  assert.ok(tones.includes("var(--status-bad)"), "冲突用错误色 token");
  assert.ok(tones.includes("var(--accent-color)"), "占用用主题色 token，不再用高饱和紫");
  assert.ok(tones.includes("color-mix("), "背景用低透明度的 token 混色");
  assert.ok(!tones.includes("#dc2626") && !tones.includes("#7c3aed") && !tones.includes("#15803d"), "不再硬编码强色值");
  assert.ok(!panel.includes("#2563eb"), "面板控件不再硬编码强蓝");
  assert.ok(panel.includes('border: "none"'), "新增工作树按钮去掉外框");
});