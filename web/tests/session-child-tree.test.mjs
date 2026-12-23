import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "vitest";

const read = (relative) => fs.readFileSync(path.resolve(import.meta.dirname, "../src", relative), "utf8");
const hook = read("components/session/useSessionChildTree.ts");

// G-SP / G-TJ：子会话树只有一个三态按钮；运行链不参与可见性，
// 但当前选中的子会话/任务组成员会在切换时一次性展开到可见层级。
test("hook owns the single three-state expansion map and clears it on selection change", () => {
  assert.match(hook, /useState<Record<string, ChildTreeMode>>\(\{\}\)|useState<ChildExpansionMap>\(\{\}\)/, "三态表初始为空");
  assert.match(hook, /setExpandedChildren\(\{\}\)/, "换会话/节点时全部复位为全收");
  assert.match(hook, /childTreeMode\(expandedChildren, key\)/, "行派生只读这一份三态表");
  assert.match(hook, /pruneChildState/, "失效的会话状态仍被清理");
});

test("no running chain can expand a child tree; selected session is revealed once", () => {
  assert.doesNotMatch(hook, /activeParents/, "不再维护选中/运行中的祖先链");
  assert.doesNotMatch(hook, /isRunningSession/, "运行中状态不再影响子会话可见性");
  assert.doesNotMatch(hook, /taskGroupShowsMembers/, "不按派生状态持续展开");
  assert.match(hook, /visibleChildSessions\(children, mode\)/, "可见子会话完全由三态决定");
});

// G-TJ 2026-11-30：切到子会话/任务组成员时，展开到它可见的位置；
// 一次选中只算一次，之后手动折叠不会被列表刷新覆盖。
test("reveal follows the selected session's full parent chain and task group, once per selection", () => {
  assert.match(hook, /appliedRevealRef\.current === selectionId/, "同一选中会话只展开一次");
  assert.match(hook, /if \(!selected\) return/, "会话数据未到达时等待，不提前占位");
  assert.match(hook, /selected\.parent_session_key/, "父链从当前会话自身出发");
  assert.match(hook, /while \(parentKey && !seen\.has\(parentKey\)\)/, "沿父链逐级向上，不重复");
  assert.match(hook, /ancestors\.push\(parent\)/, "整条祖先链都收进展开集");
  assert.match(hook, /next\[key\] = 2/, "祖先展开到全展开档，保证当前会话可见");
  assert.match(hook, /selected\.task_id/, "任务组从当前成员自身出发");
  assert.match(hook, /setExpandedTaskGroups\(\(prev\) => prev\[taskId\] \? prev : \{ \[taskId\]: true \}\)/, "只在目标任务组尚未展开时更新状态");
});

test("selected child keeps its ancestor toggle and highlight", () => {
  assert.match(hook, /selectedAncestorKeys = new Set/);
  assert.match(hook, /selectedAncestorKeys\.has\(item\.key\)/);
  assert.match(hook, /parentHighlighted: selectedAncestorKeys\.has\(item\.key\)/);
  assert.match(hook, /return changed \? next : prev/, "选中已展开的子会话不重复写展开状态");
});;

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

test("项目分组可多开，文件树展开与会话树展开互斥", () => {
  const projects = read("components/session/useMultiProjectSessionList.ts");
  assert.match(projects, /setExpandedProjects\(\(prev\) => \{/);
  assert.match(projects, /next\[candidateKey\] = true/);
  assert.match(projects, /next\[key\] = !expanded/);
  assert.doesNotMatch(projects, /childTree\.collapseTree\(\)/);
  assert.match(hook, /announceSessionTreeExpanded\(\)/);
  assert.match(hook, /onFileTreeExpanded\(\(\) =>/);
  const fileWorkspace = fs.readFileSync(path.resolve(import.meta.dirname, "../src/app/useAppFileWorkspaceState.ts"), "utf8");
  assert.match(fileWorkspace, /onSessionTreeExpanded\(\(\) => setExpanded\(\[\]\)\)/);
  const directoryAction = fs.readFileSync(path.resolve(import.meta.dirname, "../src/app/openDirectoryAction.ts"), "utf8");
  assert.match(directoryAction, /if \(isToggle && !isExpanded\) announceFileTreeExpanded\(\)/);
});;
