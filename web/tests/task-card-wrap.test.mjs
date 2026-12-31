import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

test("task-card-wrap", async () => {
// 任务卡排版在窄容器下的换行契约。
//
// 161px 双列窄卡也应给标题完整行，状态和 worktree 在上方自行换行。
const cardRows = readFileSync(new URL("../src/components/TaskCardRows.tsx", import.meta.url), "utf8");
const styles = readFileSync(new URL("../src/components/workspace/workspaceStyles.ts", import.meta.url), "utf8");

// 1) 标题行必须允许换行 —— 否则窄容器里五项仍然挤一条线，名字继续被压扁
assert.match(cardRows, /flexWrap: "wrap"/, "标题行应允许换行（窄容器里五项不再挤同一条线）");

// 2) 任务名是 2 行截断，不是单行省略号。
//    必须带 -webkit-box + WebkitLineClamp + WebkitBoxOrient 三件套才是真截断，
//    少任何一件都会退化成「不限行数的普通块」或「根本不截断」。
//    刻意不锚定属性顺序：纯重排（formatter、字母序）不该让测试红。
const clampProps = cardRows.match(
  /style=\{\{[\s\S]*?display: "-webkit-box",[\s\S]*?WebkitLineClamp: 2,[\s\S]*?WebkitBoxOrient: "vertical",[\s\S]*?\}\}/,
);
assert.ok(clampProps, "任务名应是 2 行截断（-webkit-box + WebkitLineClamp + WebkitBoxOrient 三件套齐全）");

// 标题在元信息行之外，不能和状态标签争抢宽度。
assert.match(cardRows, /<TaskWorktreeIcon state=\{worktreeTagState\} label=\{worktreeTagTitle\}[\s\S]*?<\/span>\s*<span\s+title=\{taskName\}/);
assert.match(cardRows, /title=\{taskName\}[\s\S]*?fontSize: "13px"[\s\S]*?fontWeight: 600/);
const boardBody = readFileSync(new URL("../src/components/task/TaskBoardView.tsx", import.meta.url), "utf8");
assert.match(boardBody, /<TaskCardRows[\s\S]*?marginTop: "5px"[\s\S]*?color: "var\(--text-secondary\)"[\s\S]*?fontWeight: 400/);

// 4) 长英文名/URL 也要能断，否则 break-word 不够，卡片会横向溢出撑破网格
assert.match(
  cardRows,
  /wordBreak: "break-word",\s*\n\s*overflowWrap: "anywhere"/,
  "任务名要允许在任意位置断行（长英文/URL 不该撑破卡片）",
);

// 5) 「· + 内容」必须合成一个 flex item。
//    裸的「·」自己是独立 item，换行时会留在上一行末尾、把它后面的阶段/状态推到下一行，
//    排出来是行首一个孤零零的「· worktree」（实测 161px 卡必现）。旧的 nowrap 挤不出这形态，
//    是开了 flexWrap 才引入的 —— 所以这条与 flexWrap 成对出现，缺一不可。
assert.match(
  cardRows,
  /const taskMetaPairStyle[\s\S]*?flex: "0 1 auto"/,
  "「· + 内容」应合成一个 flex item（taskMetaPairStyle）",
);
const separatorCount = (cardRows.match(/opacity: 0\.55/g) || []).length;
const pairedCount = (cardRows.match(/style=\{taskMetaPairStyle\}/g) || []).length;
assert.ok(
  pairedCount > 0 && separatorCount <= pairedCount + 1,
  `每个「·」都应包在配对容器里（分隔符 ${separatorCount} 个，配对 ${pairedCount} 处）`,
);

// 5) 操作行同样允许换行：窄卡上左侧会话 chip 与右侧按钮组也可能放不下
assert.match(cardRows, /justifyContent: "space-between", gap: "4px", flexWrap: "wrap"/, "操作行应允许换行");
assert.match(
  cardRows,
  /justifyContent: "flex-end", gap: TASK_CONTROL_GAP, marginLeft: "auto"/,
  "按钮组靠 marginLeft:auto 换行后仍贴右；键间距取共享常量",
);

// 6) 名字是卡片上信息量最高的字段，必须有 title 兜底（2 行仍装不下的超长名）
assert.match(cardRows, /title=\{taskName\}/, "任务名应带 title 兜底");

// 10) 字号必须留在行内 style —— 这条不是洁癖。
//     index.css 的分区字号缩放靠 [style*="font-size: Npx"] 属性选择器匹配行内字面量，
//     搬进 CSS 类会让整个 main 区域字号缩放静默失效（无报错、难归因）。
//     本次刻意不引入任何新 CSS 类、不动 index.css —— 两个文件都受这条约束（后者同样带行内字号）。
assert.doesNotMatch(
  cardRows,
  /className=/,
  "卡片布局不得搬到 CSS 类里：字号缩放依赖行内 [style*=\"font-size: Npx\"] 选择器",
);
assert.doesNotMatch(
  styles,
  /className=/,
  "工作台样式同样不得搬到 CSS 类里（它也带行内 fontSize，受同一条约束）",
);

// 11) 工作台和看板共用卡面与状态色，项目名避免撑宽。
const workbenchRow = readFileSync(new URL("../src/components/workspace/WorkspaceTaskRow.tsx", import.meta.url), "utf8");
assert.match(workbenchRow, /<TaskCardRows/);
assert.match(cardRows, /taskCardSurfaceStyle\(task, selected\)/);
assert.match(cardRows, /textOverflow: "ellipsis"/);
assert.match(cardRows, /color: workspaceColor \|\| "var\(--accent-color\)"[^}]*}\}>{numberLabel}/);
// 死代码 TaskCardText.tsx 必须已删除 —— 它是早期正文溢出测量方案的残留，全仓库无引用。
let taskCardText = "";
try {
  taskCardText = readFileSync(new URL("../src/components/TaskCardText.tsx", import.meta.url), "utf8");
} catch {
  taskCardText = "";
}
assert.equal(taskCardText, "", "TaskCardText.tsx 死代码必须已删除");
});


test("任务卡使用统一中性边框，选中态单独提示", async () => {
  const { taskCardSurfaceStyle } = await import("../src/components/task/taskStyles.ts");
  const states = [{ status: "pending" }, { status: "pending", started_at: "2026-12-28" },
    { status: "running" }, { status: "success" }, { status: "cancelled", last_error: "error" }];
  const cards = states.map(task => taskCardSurfaceStyle(task));
  assert.ok(cards.every(card => card.border === "1px solid var(--border-color)"));
  assert.ok(cards.every(card => card.background === "var(--menu-solid-bg, var(--menu-bg))"));
  const selected = taskCardSurfaceStyle(states[1], true);
  assert.equal(selected.background, cards[1].background);
  assert.equal(selected.border, cards[1].border);
  assert.notEqual(selected.boxShadow, cards[1].boxShadow);
});
