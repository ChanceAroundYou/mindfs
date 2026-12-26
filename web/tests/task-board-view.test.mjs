import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

test("task-board-view", async () => {
// 项目内四块看板的契约。跨项目工作台的契约已拆到 workspace-board.test.mjs。
// 2026-09 App.tsx 拆分：项目看板搬到 components/TaskBoardView.tsx，契约随文件走。
// 2026-10-07 f5c4e0d：components/ 按领域分域（action/file/session/git/task/common），路径跟着走。
const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
const bar = readFileSync(new URL("../src/components/action/ActionBar.tsx", import.meta.url), "utf8");
const viewHeader = readFileSync(new URL("../src/layout/ViewHeader.tsx", import.meta.url), "utf8");
const shell = readFileSync(new URL("../src/layout/AppShell.tsx", import.meta.url), "utf8");
const fileTree = readFileSync(new URL("../src/components/file/FileTree.tsx", import.meta.url), "utf8");
const sessionList = readFileSync(new URL("../src/components/session/SessionList.tsx", import.meta.url), "utf8");
const sessionViewer = readFileSync(new URL("../src/components/session/SessionViewer.tsx", import.meta.url), "utf8");
// 2026-10-10 组件拆分：SessionViewer 的 36px header 已搬进 SessionViewerHeader.tsx，
// 「主视图必须走共用 ViewHeader」的断言跟着走。
const sessionViewerHeader = readFileSync(new URL("../src/components/session/SessionViewerHeader.tsx", import.meta.url), "utf8");
const gitDiff = readFileSync(new URL("../src/components/git/GitDiffViewer.tsx", import.meta.url), "utf8");
const fileViewer = readFileSync(new URL("../src/components/file/FileViewer.tsx", import.meta.url), "utf8");
const board = readFileSync(new URL("../src/components/task/TaskBoardView.tsx", import.meta.url), "utf8");
const kanbanColumns = readFileSync(new URL("../src/app/useAppKanbanColumns.ts", import.meta.url), "utf8");
const listView = readFileSync(new URL("../src/components/file/DefaultListView.tsx", import.meta.url), "utf8");
const zh = readFileSync(new URL("../src/i18n/locales/zh-CN.ts", import.meta.url), "utf8");
const en = readFileSync(new URL("../src/i18n/locales/en-US.ts", import.meta.url), "utf8");

// 有项目时项目看板胜出，工作台只是「无项目」时的兜底。
assert.match(
  board,
  /if \(workspaceOpen\) return workspacePanel;\s*\n\s*if \(!currentRootId\) return null;/,
  "project board should win when a project is open; workspace is the no-project fallback",
);

// 工作台快速发起不再自己 createTask —— 它挑完项目就打开看板那套新建任务面板，
// worktree/agent/附件只有一份实现。模板入口下线后（Phase 1），面板固定使用
// 内置默认流水（user→agent），后端 stages[0].role === "user" 的要求由它保证。
assert.match(
  app,
  /const handleWorkspaceCreateTask = useCallback\(\(rootId: string, nodeId: string\) => \{\s*\n\s*openTaskCreateDialog\(rootId, nodeId\);/,
  "workspace quick launch must hand off to the shared create-task dialog, not build a second one",
);
// 面板得知道自己往哪个项目建：targetRootId 缺省才是当前项目（看板入口走这条）
assert.match(
  app,
  /const openTaskCreateDialog = useCallback\(\(targetRootId\?: string, targetNodeId\?: string\)/,
  "openTaskCreateDialog must accept the target project and node",
);
assert.match(
  app,
  /const rootId = edit\?\.targetRootId \|\| currentRootIdRef\.current;/,
  "saving must target the dialog's project, not whatever project happens to be selected",
);
assert.doesNotMatch(
  app,
  /createTask\(rootId, "", text, false, "new", "", getNodeIdForRoot\(rootId\)/,
  "the template-less createTask path must be gone",
);

// 项目看板四块布局（未开始/待处理/运行中/已结束）—— 末列是「已结束」，
// 内部按 success / cancelled / archived 分组。pending 由 started_at 拆成未开始与待处理。
assert.match(
  kanbanColumns,
  /const kanbanColumns: KanbanColumn\[\] = \[[\s\S]*?t\("task\.column\.pending"\)[\s\S]*?t\("task\.column\.waitingUser"\)[\s\S]*?t\("task\.column\.running"\)[\s\S]*?t\("task\.column\.ended"\)/,
  "the board should have exactly four blocks, ending with 已结束",
);
assert.doesNotMatch(
  kanbanColumns,
  /name: t\("task\.column\.failed"\)/,
  "失败/取消 must be merged into the 已结束 block, not its own column",
);
assert.match(
  kanbanColumns,
  /t\("task\.column\.ended"\)[\s\S]*?key: "success"[\s\S]*?task\.status === "success"[\s\S]*?key: "cancelled"[\s\S]*?task\.status === "cancelled"[\s\S]*?key: "archived"[\s\S]*?!!task\.archived_at/,
  "已结束 must group success / cancelled / archived without overlapping",
);
// 每块高度必须封顶，不能是 minmax(0,1fr)：父容器高度 auto、无上限时 1fr 退化成
// 「视口的一半」，移动端四块两行直接撑到两个屏 —— 那正是 minmax(0,1fr) 那版的 bug。
// 移动端 calc(50% - 3px) 两行加 gap 恰好等于可用高度；桌面由容器宽度决定行数。
assert.match(
  board,
  /gridAutoRows: isMobile \? "calc\(50% - 3px\)" : undefined,/,
  "mobile blocks must each be capped at half the available height, or four blocks span two screens",
);
// 百分比行高要有个确定高度才能解析，缺了它 50% 会退回 auto（等于没封顶）。
// height:"100%" 必须落在这层网格自己的 style 上，DefaultListView 的 topContent
// 包裹层负责把确定高度一路传下来（那层也要有 height + display:flex）。
assert.match(
  board,
  /display: "grid",[\s\S]{0,300}?height: "100%",/,
  "the grid needs a definite height for the percentage rows to resolve",
);
assert.match(
  listView,
  /showTaskKanban && topContent[\s\S]{0,900}?height: "100%",[\s\S]{0,120}?display: "flex"/,
  "the topContent wrapper must be a sized flex column, or nothing below it can flex",
);
// 内边距跟着设备走，对齐工作台容器（6px 8px）。移动端底部贴输入区不留空带。
assert.match(
  listView,
  /padding: isMobile \? "6px 8px 0" : "6px 8px"/,
  "padding aligns with workbench container (6px 8px); mobile drops bottom padding",
);
// 桌面列高曾经写死 calc(100dvh - 96px)，那套魔法数已随根容器的 flex:1 退休。
// 只看样式值不看注释 —— 注释里得留着「为什么删掉」，否则下一个人会再加回来。
// 剥 /* */ 块注释：从 /* 起跳到最近的 */ 为止（.tsx 里没有嵌套）。
const boardStyleValues = board.replace(/\/\*[\s\S]*?\*\//g, "");
assert.doesNotMatch(
  boardStyleValues,
  /100dvh/,
  "no dvh magic numbers left in the board styles — height comes from the flex chain",
);
// 列必须能撑满网格行：默认的 stretch 才行，alignItems:"start" 会退回内容高度。
assert.doesNotMatch(
  board,
  /alignItems: "start"/,
  "columns must stretch to the grid row, or the bottom gap comes right back",
);
assert.match(
  board,
  /height: columnCollapsed \? "auto" : "100%",/,
  "collapsed columns may shrink, open ones fill their row",
);
// 归档组默认收起（终态卡片已经收起来了）；完成/取消两组仍默认展开，点分组头可单独切换。
assert.match(
  app,
  /const \[collapsedTaskCompletionGroups, setCollapsedTaskCompletionGroups\] = useState<Set<string>>\(\(\) => new Set\(\["archived"\]\)\);/,
  "archived group should start collapsed while completion/cancelled groups start expanded",
);

// 会话界面只在对话态（主区）与文件态（悬浮框）出现；看板/工作台不得有输入区。
// 移动端呼出左右侧栏的按钮由各视图共用的 ViewHeader 渲染进 header 两侧（仅移动端），
// 不再是 ActionBar 里的一条独立 footer 行。
assert.match(
  app,
  /hideComposer=\{mainView === "board" \|\| mainView === "workspace"\}/,
  "the conversation composer must not render in the board or workspace views",
);
assert.match(
  bar,
  /if \(hideComposer\) \{\s*return null;\s*\}/,
  "the composer-less bar must not render the sidebar toggles — they live in the shared ViewHeader",
);
// 共用 header：移动端才插按钮，桌面端 children 直接渲染（零行为变化）。
// 侧栏（FileTree / SessionList）传 showToggles={false}，不显示切换按钮。
assert.match(
  viewHeader,
  /showButtons \? toggleButton\("left"\) : null[\s\S]*?showButtons \? toggleButton\("right"\) : null/,
  "the shared ViewHeader must render both sidebar toggles on mobile",
);
assert.match(
  viewHeader,
  /onClick=\{\(\) => ctx\.toggle\(side\)\}/,
  "the shared ViewHeader's toggles must call into the shell's rail toggle",
);
assert.match(
  viewHeader,
  /width: "28px",\s*height: "28px",\s*minWidth: "28px"/,
  "toggle buttons must be 28×28",
);
// 2026-10-19 G-AR：图标按物理侧栏区分（圆角矩形 + 竖分隔线），不再按文件/会话内容区分。
assert.match(
  viewHeader,
  /const sidebarIcon = \(side: "left" \| "right"\) =>/,
  "the sidebar toggle icon must be chosen by physical side",
);
assert.match(
  viewHeader,
  /<rect x="3" y="4" width="18" height="16" rx="2" \/>/,
  "the sidebar toggle icon must be a rounded rect",
);
assert.ok(
  !viewHeader.includes("leftIsSession") && !viewHeader.includes("rightIsSession"),
  "leftIsSession/rightIsSession are dead once the icon follows physical side",
);
assert.ok(
  !shell.includes("leftIsSession") && !shell.includes("rightIsSession"),
  "AppShell must not hand dead is-session flags to the header context",
);
assert.match(
  shell,
  /toggle: toggleRail/,
  "AppShell must hand its rail toggle to the shared header via context",
);
// 每个主视图的 36px header 都必须走共用组件，否则移动端在该视图开不出侧栏。
for (const [name, src] of [
  ["FileTree", fileTree],
  ["SessionList", sessionList],
  ["SessionViewer", sessionViewerHeader],
  ["GitDiffViewer", gitDiff],
  ["FileViewer", fileViewer],
  ["DefaultListView", listView],
]) {
  assert.match(src, /<ViewHeader/, `${name} must use the shared ViewHeader`);
  assert.match(src, /<\/ViewHeader>/, `${name} must close its shared ViewHeader`);
}
// 侧栏自身不显示切换按钮（侧栏已经可见，不需要切换）。
assert.match(fileTree, /showToggles=\{false\}/, "FileTree (left sidebar) must not show toggle buttons");
assert.match(sessionList, /showToggles=\{false\}/, "SessionList (right sidebar) must not show toggle buttons");
// 中间主栏的面板显示切换按钮。
for (const [name, src] of [
  ["SessionViewer", sessionViewerHeader],
  ["GitDiffViewer", gitDiff],
  ["FileViewer", fileViewer],
  ["DefaultListView", listView],
]) {
  assert.doesNotMatch(src, /showToggles=\{false\}/, `${name} (main view) must show toggle buttons`);
}
assert.match(
  app,
  /onSessionClick=\{\(\) => \{[\s\S]*?if \(!canOpenSessionDrawer\) return;/,
  "the drawer toggle must reuse canOpenSessionDrawer instead of recomputing a narrower predicate",
);
assert.match(
  app,
  /const isBoundSessionInMain =[\s\S]*?mainView === "chat";/,
  "「session is in the main pane」must require the chat mode, or the files-view drawer becomes unreachable",
);
// 未选中会话的空态也要带 ViewHeader。移动端侧栏切换按钮只挂在各视图 header 上，
// 空态没有 header 就一个按钮都没有 —— 用户停在空态时开不出任何侧栏（实测卡死）。
assert.match(
  app,
  /if \(mainView === "chat" && !selectedSession\) \{[\s\S]*?<ViewHeader \/>/,
  "the empty chat state must render a ViewHeader, or mobile users get stuck with no sidebar toggles",
);
// 插件信任面板同样整块顶替主区（裸 div，里面没有带 header 的组件），同一个坑。
assert.match(
  app,
  /else if \(activePendingPluginTrust\) \{[\s\S]*?<ViewHeader \/>/,
  "the plugin-trust panel must render a ViewHeader too — it also replaces the whole main pane",
);
// 插件渲染的文件预览也必须用共享 header，否则移动端用户无法从文件内容页切换左右侧栏。
assert.match(
  app,
  /if \(pluginRender && pluginRender\.output\) \{[\s\S]*?<ViewHeader[\s\S]*?\{t\("plugin\.rawFile"\)\}/,
  "the plugin-rendered file preview must use the shared header so mobile users can open either sidebar",
);

// 四块的文案是定死的：未开始 / 待处理 / 运行中 / 已结束，已结束内分 完成 / 取消 / 归档
for (const [key, label] of [
  ["task.column.pending", "未开始"],
  ["task.column.waitingUser", "待处理"],
  ["task.column.running", "运行中"],
  ["task.column.ended", "已结束"],
  ["task.group.completed", "完成"],
  ["task.group.cancelled", "取消"],
  ["task.group.archived", "归档"],
]) {
  assert.ok(
    zh.includes(`"${key}": "${label}"`),
    `${key} should read 「${label}」`,
  );
}

// 看板不得丢弃终态任务：#11(cancelled)/#13(success) 曾因此在子看板下整张消失，
// 连「已结束」列都进不去。「已结束」列唯一的任务来源就是 success/fail/cancelled，
// 筛选阶段再滤一道终态，列就必然是空的。模板筛选已下线（Phase 1）：直接落全量。
assert.match(
  app,
  /setKanbanTasks\(allTasks\);/,
  "the board must receive every task — no template filter, no extra terminal filter",
);
assert.doesNotMatch(
  app,
  /filtered\.filter\(isUnfinishedKanbanTask\)/,
  "no extra 'unfinished' filter — it silently empties the 已结束 column in sub-boards",
);
assert.doesNotMatch(
  app,
  /import[^;]*isUnfinishedKanbanTask[^;]*from "\.\/app\/appTask"/,
  "isUnfinishedKanbanTask should be gone once nothing calls it",
);
// —— 2026-09-24 两处回归守卫 ——

// 1) 「已完成」分组曾整组消失
//    App 侧构造已结束列的 groups 时带 .filter(g => g.tasks.length > 0)，空组被删；
//    而 TaskBoardView 用「groups 非空」决定走不走分组渲染 —— 于是「已完成」没任务、
//    「已取消」有任务时，前者连标题都不渲染，列头却仍按 tasks.length 显示两状态总和。
//    观感就是「列头有数字、里面是空的 / 找不到该组」。
assert.doesNotMatch(
  app,
  /\}\]\.filter\(\(group\) => group\.tasks\.length > 0\)/,
  "已结束列的 groups 不能滤掉空分组，否则「已完成」会整组消失",
);

// 2) 全部看板与子看板共用同一张卡片
//    卡片正文统一由 TaskCardRows 渲染，不再按「全部/子」筛选态分叉出两套 DOM。
const cardStart = board.indexOf("<article");
const cardEnd = board.indexOf("</article>", cardStart);
const cardJsx = board.slice(cardStart, cardEnd);
assert.match(cardJsx, /<TaskCardRows/, "看板卡片必须走共享的 TaskCardRows");
assert.equal(
  (board.match(/<TaskCardRows/g) || []).length,
  1,
  "看板里只应有一处卡片正文渲染，不能按筛选态各渲染一套",
);

// 3) worktree badge 曾经渲染两份（标题条一份、输入行右侧一份），只留标题条那份。
//    标题行/操作行已抽进 TaskCardRows（看板和工作台共用），契约跟着文件走。
const cardRows = readFileSync(new URL("../src/components/task/TaskCardRows.tsx", import.meta.url), "utf8");
assert.equal(
  (cardRows.match(/style=\{taskWorktreeTagStyle\(worktreeTagState\)\}/g) || []).length,
  1,
  "worktree badge 在卡片里只应渲染一次",
);
// 第二个参数是「目录已被删」的失效态，派生自服务端字段而不是 create_worktree 本身 ——
// 后者树没了也照样为 true，徽标于是显示一个自信的绿色 worktree。
assert.match(
  cardRows,
  /const worktreeMissing = worktreeEnabled && task\.worktree_missing === true;/,
  "徽标必须看派生的 worktree_missing，不能只看 create_worktree",
);
// 目录不在的那一档读「已收尾」，tooltip 必须是那一档自己的 —— 复用「已开启 worktree」
// 等于告诉用户「树还在」，而它已经没了。
assert.match(
  cardRows,
  /worktreeTagState === "finished"\s*\?\s*t\("task\.worktreeFinishedTitle"\)/,
  "已收尾态要有自己的 tooltip，别复用「已开启 worktree」",
);
assert.match(cardRows, /style=\{taskWorktreeTagStyle\(worktreeTagState\)\}/, "标题条应保留 worktree badge");
// 已收尾**不给重建入口**（2026-10-06 用户要求）：重建键原本只在 worktree_missing
// （= 目录已经不在）时出现，而目录不在就等于已收尾 —— 收完尾的任务没有树可执行、
// 也没有树可拆，「点重建恢复后再执行」是一句兑现不了的承诺。
// 那个局面该给的是「完成」（canComplete 的反面判据）。
assert.doesNotMatch(
  cardRows,
  /TaskRebuildWorktreeIcon/,
  "已收尾的卡片不该再出现重建 worktree 的黄色循环键",
);
// 完成只给「待处理 / 暂停」：未开始没有产出可交付（给「开始」），运行中要先「终止」。
// 2026-11-22 起判据只写在 taskCardActions.ts，卡片与详情共读。
const cardActions = readFileSync(new URL("../src/components/task/taskCardActions.ts", import.meta.url), "utf8");
assert.match(
  cardRows,
  /const buttons = taskActionButtons\(task\);/,
  "卡片渲染共享动作表（完成也在内）",
);
assert.match(
  cardActions,
  /actions[.]push[(]"complete"[)];/,
  "「完成」仍由共享动作表给出",
);
assert.doesNotMatch(
  cardActions,
  /status !== "running"[^\n]*"complete"/,
  "运行中不该再有「完成」：那个位置只剩「终止」",
);
assert.match(
  cardRows,
  /const worktreeMissing = worktreeEnabled && task[.]worktree_missing === true;/,
  "worktreeMissing 仍是徽标档位的判据",
);
// 收尾键的判据只剩「worktree 还在」（2026-10-07）：去掉了 has_agent_stage ——
// 它会让「有 worktree 但没有 agent 段」的任务永远拿不到收尾键，而那种任务恰恰最
// 需要它（没有 agent 去 commit，只能服务端直接机械清场）。服务端已同步。
// 2026-11-22 起这份判据只写在 taskCardActions.ts，卡片与详情图标行同源。
assert.match(
  cardRows,
  /const buttons = taskActionButtons\(task\);/,
  "canFinishWorktree 从共享动作表派生",
);
assert.match(
  cardActions,
  /task[.]create_worktree === true && !!task[.]worktree_path && task[.]worktree_missing !== true;/,
  "canFinishWorktree 只剩 worktree 三态，不再要求有 agent 段",
);
assert.doesNotMatch(
  cardRows,
  /has_agent_stage/,
  "has_agent_stage 已删：stages 补齐投影后它是纯冗余字段，留着只会让下一个人猜以哪个为准",
);
// 看板仍要渲染正文（可展开），工作台不传 children —— 那一段因此只存在于看板一侧
assert.match(
  board,
  /<TaskCardRows[\s\S]*?>\s*<div\s*\n\s*style=\{\{\s*\n\s*marginTop: "5px"/,
  "the board keeps the task body row, passed as TaskCardRows children",
);
// 长正文必须还能展开。展开开关跟着正文住在看板这一侧的 children 里 ——
// 共享的 TaskCardRows 不碰正文，也就不该有它的开关。曾经把开关连同正文一起
// 搬进共享组件，结果工作台不传 children 时开关也没了，看板上的长正文永久卡在 3 行。
assert.match(
  board,
  /const inputNeedsToggle = firstInput\.length > 120 \|\| firstInput\.split\(\/\\r\?\\n\/\)\.length > 3;/,
  "a body longer than 3 lines must still be expandable",
);
assert.match(
  board,
  /\{inputNeedsToggle \? \([\s\S]*?setExpandedTaskInputIds\(\(prev\) =>[\s\S]*?<TaskExpandIcon collapsed=\{!inputExpanded\} \/>[\s\S]*?<\/TaskCardRows>/,
  "the expand toggle must render on the board side, inside the body children",
);
assert.doesNotMatch(
  cardRows,
  /TaskExpandIcon|expandedTaskInputIds|setExpandedTaskInputIds/,
  "the shared card rows must not own the body expand toggle — it controls something the workbench does not render",
);

// —— 2026-10-07 卡片视觉件回归守卫 ——

// 0) 列头保留灰底：列头是看板的「栏目标签」，灰底让它与卡片内容区分开。
//    只钉「有灰底」本身；圆角/空隙由下一条断言覆盖，别在这里要求属性相邻。
assert.match(
  board,
  /minHeight: "34px",\s*background: "rgba\(148, 163, 184, 0\.08\)"/,
  "列头必须保留灰底（rgba(148,163,184,0.08)）",
);
// 列头灰底做圆角，下方与第一个任务卡留空隙（marginBottom）。
assert.match(
  board,
  /borderRadius: "6px",\s*borderBottom: "1px solid var\(--border-color\)",\s*padding: "7px 9px",\s*marginBottom: "6px"/,
  "列头灰底必须圆角，且与下方任务卡留 6px 空隙",
);

// 1) 「待处理」列必须显示状态文字（用户实测：该列卡片只有名字 + worktree 标签，
//    没有任何状态指示）。走 TaskCardRows 现有 showStatus 路径，与工作台卡同一渲染。
assert.match(
  board,
  /const showTaskStatus = column\.index === 1 \|\| column\.index === 3;/,
  "「待处理」与「已结束」列必须显示状态文字",
);

// 2) 列框已移除：border/圆角/浅灰底/overflow 四件必须成组消失。
//    框占 2px 宽、列表 padding 又占 16px，卡片被挤窄；去掉后卡片宽约 6px。
assert.doesNotMatch(
  board,
  /border: "1px solid var\(--border-color\)",\s*borderRadius: "8px",\s*background: "rgba\(148, 163, 184, 0\.06\)",\s*overflow: "hidden"/,
  "列框（border+圆角+浅灰底+overflow）必须整组移除 —— 它把卡片挤窄 2px",
);

// 3) 列内列表必须用 FloatingScroll：原生滚动条占 6px 宽，浮动拇指不占。
//    padding 归零 —— 卡片左右各让出 6px，与工作台卡片等宽。
assert.match(
  board,
  /<FloatingScroll style=\{\{ padding: "0", display: "flex", flexDirection: "column", gap: "6px" \}\}>/,
  "列内列表必须用 FloatingScroll（浮动滚动条），padding 归零让卡片对齐工作台宽度",
);
assert.match(
  readFileSync(new URL("../src/components/common/FloatingScroll.tsx", import.meta.url), "utf8"),
  /className="mindfs-floating-scroll"/,
  "FloatingScroll 的滚动容器必须带 mindfs-floating-scroll 类（WebKit 隐藏原生滚动条）",
);
assert.match(
  readFileSync(new URL("../src/index.css", import.meta.url), "utf8"),
  /\.mindfs-floating-scroll::-webkit-scrollbar \{\s*display: none;\s*\}/,
  "index.css 必须有 .mindfs-floating-scroll 的 webkit 滚动条隐藏规则",
);

console.log("task-board-view.test.mjs: OK");
});
