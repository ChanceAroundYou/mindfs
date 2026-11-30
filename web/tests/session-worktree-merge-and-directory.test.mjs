import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";
import {
  worktreeMergeAction,
  worktreeMergeMode,
} from "../src/components/session/sessionWorktreeView.ts";

// 已合入项不再露出「合入主分支」；可点/不可点必须由具体原因决定，并在按钮上说明。
test("worktreeMergeMode 区分直接合并、冲突待解、已合入与不可合并", () => {
  assert.equal(worktreeMergeMode({ branch: "feat", mergeable: true }), "clean");
  assert.equal(worktreeMergeMode({ branch: "feat", blocked_reason: "合并会冲突：a.ts" }), "conflict");
  assert.equal(worktreeMergeMode({ branch: "feat", merged: true }), "merged");
  assert.equal(worktreeMergeMode({ branch: "feat" }), "unavailable");
  assert.equal(worktreeMergeMode({}), "unavailable");
});

test("worktreeMergeAction 已合入项隐藏合入按钮，禁用项给出具体原因", () => {
  assert.deepEqual(worktreeMergeAction({ branch: "feat", merged: true, mergeable: true }, true), {
    visible: false,
    enabled: false,
    reason: "merged",
  });
  assert.deepEqual(worktreeMergeAction({ is_main: true, branch: "main" }, true), {
    visible: false,
    enabled: false,
    reason: "main",
  });
  assert.deepEqual(worktreeMergeAction({ branch: "feat", mergeable: true }, true), {
    visible: true,
    enabled: true,
    reason: "ready",
  });
  assert.deepEqual(worktreeMergeAction({ branch: "feat", blocked_reason: "冲突：a.ts" }, true), {
    visible: true,
    enabled: true,
    reason: "conflict",
  });
  assert.deepEqual(
    worktreeMergeAction({ branch: "feat", mergeable: true, owned_by_task: "task-1" }, true),
    { visible: true, enabled: false, reason: "occupied" },
  );
  assert.deepEqual(worktreeMergeAction({ mergeable: true }, true), {
    visible: true,
    enabled: false,
    reason: "noBranch",
  });
  assert.deepEqual(worktreeMergeAction({ branch: "feat", mergeable: true }, false), {
    visible: true,
    enabled: false,
    reason: "noBinding",
  });
  assert.deepEqual(worktreeMergeAction({ branch: "feat" }, true), {
    visible: true,
    enabled: false,
    reason: "blocked",
  });
  // 冲突只是发 agent prompt，不依赖会话可 repoint；仍然允许点击。
  assert.deepEqual(worktreeMergeAction({ branch: "feat", blocked_reason: "冲突：a.ts" }, false), {
    visible: true,
    enabled: true,
    reason: "conflict",
  });
});

test("合入按钮按状态给出清晰原因且不再渲染已合入项", () => {
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  const zh = readFileSync(new URL("../src/i18n/locales/zh-CN-sessions.ts", import.meta.url), "utf8");
  const en = readFileSync(new URL("../src/i18n/locales/en-US-sessions.ts", import.meta.url), "utf8");
  assert.ok(parts.includes("worktreeMergeAction("), "合入按钮的可用性由可测规则决定");
  assert.ok(parts.includes("mergeAction.visible"), "已合入项不渲染合入按钮");
  assert.ok(parts.includes("title={action.title}"), "每个按钮都要说明为什么可点或不可点");
  for (const key of [
    "sessionWorktree.mergeHintReady",
    "sessionWorktree.mergeHintConflict",
    "sessionWorktree.mergeHintMerged",
    "sessionWorktree.mergeHintOccupied",
    "sessionWorktree.mergeHintDetached",
    "sessionWorktree.mergeHintNoBinding",
    "sessionWorktree.mergeHintBlocked",
    "sessionWorktree.mergeHintMain",
  ]) {
    assert.ok(zh.includes(`"${key}"`), `中文缺少 ${key}`);
    assert.ok(en.includes(`"${key}"`), `英文缺少 ${key}`);
  }
});

test("会话目录用上箭头加紧凑面包屑，下拉只列同级目录和底部确认", () => {
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  const picker = readFileSync(new URL("../src/components/session/SessionDirectoryPicker.tsx", import.meta.url), "utf8");
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  const zh = readFileSync(new URL("../src/i18n/locales/zh-CN-workspace.ts", import.meta.url), "utf8");
  const en = readFileSync(new URL("../src/i18n/locales/en-US-workspace.ts", import.meta.url), "utf8");
  const cwd = parts.slice(parts.indexOf("export function CurrentCwd"), parts.indexOf("export function WorktreeList"));

  assert.ok(cwd.includes('<PathBreadcrumb'), "会话目录直接复用已有的紧凑面包屑");
  assert.ok(cwd.includes('t("projectAdd.goUp")'), "上一级按钮复用已有文案");
  assert.ok(cwd.includes('points="18 15 12 9 6 15"'), "上一级按钮是向上的箭头");
  assert.ok(!cwd.includes('minHeight: "30px"'), "目录不再画成输入框");
  assert.ok(!cwd.includes('border: "1px solid var(--border-color)"'), "面包屑外层不要边框");

  assert.ok(!picker.includes("LocalPanel"), "下拉里不再嵌一套 LocalPanel 面包屑");
  assert.ok(!picker.includes("<input"), "下拉里不再有自由输入路径");
  assert.ok(!picker.includes("PathBreadcrumb"), "下拉里不重复当前目录路径");
  assert.ok(picker.includes("localState.items.map("), "下拉只列当前目录的同级条目");
  assert.ok(picker.includes('maxHeight: "240px"'), "列表高度与新建项目选目录一致");
  assert.ok(picker.includes('overflow: "auto"'), "列表超高时滚动");
  assert.ok(picker.includes('points="9 18 15 12 9 6"'), "列表行保留右箭头");
  assert.ok(picker.includes("setSelectedPath(item.path)"), "点名称只选中目录");
  assert.ok(picker.includes("void load(item.path)"), "点右箭头才进入目录");
  assert.ok(picker.includes("anchorRect.width"), "下拉宽度跟随面包屑宽度");
  assert.ok(!picker.includes("380"), "不再用固定宽度");
  assert.ok(picker.includes('t("session.dirPicker.confirm")'), "底部保留确认控件");
  assert.ok(panel.includes("cwdRef.current?.getBoundingClientRect()"), "面包屑宽度来自锚点");

  assert.ok(zh.includes('"projectAdd.goUp"'), "中文有上一级文案");
  assert.ok(en.includes('"projectAdd.goUp"'), "英文有上一级文案");
});

test("工作目录下方不再显示分支名", () => {
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  assert.ok(!parts.includes("branch?: string"), "CurrentCwd 不再接收分支名");
  assert.ok(!parts.includes("{branch}"), "工作目录下方不再渲染分支名");
  assert.ok(!panel.includes("branch={state.cwd_branch}"), "面板不再把分支名传给 CurrentCwd");
});

test("运行中提示是会话目录标题右侧的红色胶囊", () => {
  const panel = readFileSync(new URL("../src/components/session/SessionWorktreePanel.tsx", import.meta.url), "utf8");
  assert.ok(panel.includes("pill?:"), "SectionTitle 支持标题右侧胶囊");
  assert.ok(panel.includes("var(--status-bad)"), "运行中胶囊使用错误色");
  assert.ok(
    panel.includes('hint === "running" ? (') && panel.includes('t("sessionWorktree.runningBlocked")'),
    "运行中文案进入标题胶囊",
  );
  const oldHint = panel.indexOf('{hint ? (\\n          <Hint>');
  assert.equal(oldHint, -1, "运行中提示不再落在标题下方的普通提示行");
});

test("会话目录面板里的路径完整显示，不省略", () => {
  const breadcrumb = readFileSync(new URL("../src/components/file/PathBreadcrumb.tsx", import.meta.url), "utf8");
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  assert.ok(breadcrumb.includes("showFull?: boolean"), "面包屑支持完整显示模式");
  assert.ok(breadcrumb.includes("showFull || segments.length <= 3"), "完整模式不裁掉前面的路径段");
  assert.ok(breadcrumb.includes("flexWrap: showFull"), "完整模式允许换行而不是省略");
  assert.ok(parts.includes("showFull"), "会话目录启用完整路径");
});

test("工作树名称加粗", () => {
  const parts = readFileSync(new URL("../src/components/session/SessionWorktreeParts.tsx", import.meta.url), "utf8");
  const start = parts.indexOf("{item.branch ||");
  const branchRow = parts.slice(parts.lastIndexOf("<div", start), parts.indexOf("</div>", start));
  assert.ok(branchRow.includes("fontWeight: 600"), "工作树名称要加粗");
});
