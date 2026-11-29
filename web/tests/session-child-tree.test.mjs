import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "vitest";

const read = (relative) => fs.readFileSync(path.resolve(import.meta.dirname, "../src", relative), "utf8");
const hook = read("components/session/useSessionChildTree.ts");

// G-SP 2026-11-29：子会话树只剩一个三态按钮。默认全收，没有「选中/运行中自动展开」。
test("hook owns the single three-state expansion map and clears it on selection change", () => {
  assert.match(hook, /useState<Record<string, ChildTreeMode>>\(\{\}\)|useState<ChildExpansionMap>\(\{\}\)/, "三态表初始为空");
  assert.match(hook, /setExpandedChildren\(\{\}\)/, "换会话/节点时全部复位为全收");
  assert.match(hook, /childTreeMode\(expandedChildren, key\)/, "行派生只读这一份三态表");
  assert.match(hook, /pruneChildState/, "失效的会话状态仍被清理");
});

test("no selected/running ancestor chain or task-group forcing can expand a child tree by default", () => {
  assert.doesNotMatch(hook, /activeParents/, "不再维护选中/运行中的祖先链");
  assert.doesNotMatch(hook, /isRunningSession/, "运行中状态不再影响子会话可见性");
  assert.doesNotMatch(hook, /taskGroupShowsMembers/, "选中的任务组成员不再自动展开");
  assert.match(hook, /visibleChildSessions\(children, mode\)/, "可见子会话完全由三态决定");
});

test("only the selected parent gets a card toggle, and it reports the current mode", () => {
  assert.match(
    hook,
    /scopeMatches && item\.key === selectedKey && children\.length > 0[\s\S]{0,100}\? \{\s*mode,\s*loading: !!loadingChildren\[key\],\s*childCount: children\.length,\s*hasMore: !!childrenHasMore\[key\],\s*\}/,
    "按钮仍只挂在被选中的父会话卡上，并带当前档位",
  );
});

test("the card toggle cycles all three states through one shared action", () => {
  assert.match(hook, /const cycleChild = async \(\s*parent: SessionItem,\s*toggle: ChildTreeToggleState/, "三态循环复用同一动作");
  assert.match(hook, /const next = nextChildMode\(toggle\.mode, toggle\.childCount, toggle\.hasMore\)/, "循环顺序由纯函数唯一决定");
  assert.match(hook, /\[key\]: next/, "写入的是当前作用域的键");
  assert.doesNotMatch(hook, /collapseChild/, "不再保留单独的收起入口");
});

test("load-more is pagination only and exists in the fully expanded state", () => {
  assert.match(hook, /const loadMoreChildren = async \(row/, "加载更多与三态循环彻底分开");
  assert.match(hook, /if \(mode === 2 && childrenHasMore\[key\]\)/, "只有全展开才可能出加载更多行");
  assert.match(hook, /rows\.push\(\{ type: "child-toggle", parent: item \}\)/, "文本行不再带 expanded");
});

test("both sidebar paths delegate child trees to the shared hook", () => {
  const single = read("components/session/SessionList.tsx");
  const multi = read("components/session/useMultiProjectSessionList.ts");
  assert.match(single, /useSessionChildTree\(/);
  assert.match(multi, /useSessionChildTree\(/);
  assert.match(multi, /selectedScope: \{ rootId: selectedRootId, nodeId: selectedNodeId \}/, "multi-project selection remains node-scoped");
});
