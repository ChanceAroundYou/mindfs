import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

test("task-card-parity", async () => {
// 看板卡与工作台卡必须是**同一张卡**（2026-10-07）。
//
// 两侧早就引用同一个组件 TaskCardRows.tsx，但数据不是同一份：项目看板拿完整任务，
// 工作台拿 /api/tasks/overview 的投影。投影是手写的允许清单，于是同一个任务在两边
// 长出不同的按钮和徽标 —— 用户实测到的是「看板卡有小图标、工作台没有」「工作台
// 有 worktree 的卡片没有收尾键」「同一个任务两边按钮不一样」。
//
// 这条测试从**消费者**那一侧钉：把同一份任务数据喂给两个渲染入口，断言按钮集合与
// 徽标集合逐项相等。投影少一个字段 → 工作台那一侧少一个键 → 红。
//
// 服务端那一半由 server/internal/api/http_tasks_overview_card_parity_test.go 守
// （它从 TaskCardRows.tsx 源码里抽出所有字段读取，断言投影全都带）。两条合起来才
// 闭合：那条保证「数据够」，这条保证「两侧用得一样」。

const cardRows = readFileSync(new URL("../src/components/task/TaskCardRows.tsx", import.meta.url), "utf8");
const finishButton = readFileSync(new URL("../src/components/task/TaskCardFinishButton.tsx", import.meta.url), "utf8");
const board = readFileSync(new URL("../src/components/task/TaskBoardView.tsx", import.meta.url), "utf8");
const taskRow = readFileSync(new URL("../src/components/workspace/WorkspaceTaskRow.tsx", import.meta.url), "utf8");
const types = readFileSync(new URL("../src/shared/taskTypes.ts", import.meta.url), "utf8");
const cardActions = readFileSync(new URL("../src/components/task/taskCardActions.ts", import.meta.url), "utf8");
const zh = readFileSync(new URL("../src/i18n/locales/zh-CN.ts", import.meta.url), "utf8");

// ── 1. 两侧必须引用同一个卡片组件 ────────────────────────────────────────────
// 这是「同一张卡」的前提。谁再复制一份卡片实现，这里会红。
assert.match(
  board,
  /from "\.\/TaskCardRows"|from "\.\.\/task\/TaskCardRows"/,
  "the project board must render the shared TaskCardRows",
);
assert.match(
  taskRow,
  /from "\.\.\/task\/TaskCardRows"/,
  "the workspace row must render the same shared TaskCardRows",
);

// ── 2. 错误图标只能出现一次 ──────────────────────────────────────────────────
// 工作台恒显示状态文字（看板只有「待处理/已结束」列才显示），旧失败任务的红色错误图标
// 会被画两次：一次在状态文字里，一次在 aux 徽章里。hideSessionError 就是那把开关，
// 两侧必须传同一个值。
assert.match(
  board,
  /hideSessionError=\{showTaskStatus && task\.status === "cancelled"\}/,
  "the board suppresses the aux error icon when the status text already shows failure",
);
assert.match(
  taskRow,
  /hideSessionError=\{false\}/,
  "the workspace row keeps the aux error icon visible for cancelled tasks too",
);

// ── 3. 收尾键的判据只有一处 ──────────────────────────────────────────────────
// 判据只剩 worktree 三态，并且只写在 taskCardActions.ts 一处：卡片与详情图标行
// 都读它，任何一侧再抄一遍条件就是「一处显示一个、另一处却有好几个」的来源。
assert.match(
  cardRows,
  /const buttons = taskActionButtons\(task\);/,
  "the card must render the shared action list (finish included)",
);
assert.match(
  cardActions,
  /return task\.create_worktree === true && !!task\.worktree_path && task\.worktree_missing !== true;/,
  "the finish gate is worktree-liveness only",
);
assert.doesNotMatch(
  cardRows,
  /has_agent_stage/,
  "has_agent_stage must be gone from the card — it is redundant once the projection carries stages",
);

// ── 4. 完成键只被「正在跑」和终态挡住 ──────────────────────────────────────
// 会话模型下没有「推进」可言：任务不在跑、也不是终态，就允许收口。
assert.match(
  cardRows,
  /const buttons = taskActionButtons\(task\);/,
  "完成 must come from the shared action list too",
);
assert.match(
  cardActions,
  /actions\.push\("complete"\);/,
  "完成 must come from the shared non-terminal branch (running returns terminate earlier)",
);

// ── 5. 终态任务只要 worktree 还在就必须有收尾键 ──────────────────────────────
// 用户原话：「只要还有 worktree 就必须有收尾键」。收尾键因此不能住在 !terminal
// 分支里 —— 判据在 canFinishWorktree，两个分支各自 push 一次。
assert.equal(
  (cardActions.match(/if \(canFinishWorktree\(task\)\) actions\.push\("finish-worktree"\);/g) || []).length,
  2,
  "the finish key must be produced in BOTH the non-terminal and the terminal branch",
);
assert.match(
  finishButton,
  /function TaskCardFinishButton\(/,
  "the finish button stays extracted so the card can render it without duplicating markup",
);
assert.match(cardRows, /if \(key === "finish-worktree"\) \{\s*return <TaskCardFinishButton/, "the card renders it from the shared key list");
assert.match(finishButton, /onMove\(task, "finish-worktree"\)/, "the extracted finish button preserves its action");
// 终态里收尾排在返回 / 归档之前（taskCardActions 的推入顺序），删除永远最后。
assert.match(
  cardActions,
  /if \(canFinishWorktree\(task\)\) actions\.push\("finish-worktree"\);\n\s*actions\.push\("reopen", "archive-task"\);/,
  "in the terminal branch the finish key comes before reopen/archive",
);
assert.match(
  cardActions,
  /if \(isTerminalKanbanTask\(task\)\) keys\.push\("delete-task"\);/,
  "delete is always appended last",
);

// ── 6. 投影必须带上卡片读的每个待办/错误标记 ────────────────────────────────
// 这是「看板有小图标、工作台没有」的根因：投影丢字段。
// G-WTQ 后 aux_flags 整组退役：worker ask 走 pending_asks，错误走 last_error，
// plan/todo/task 内容徽标不再来自任务行。服务端那条测试从源码抽字段逐条断言；
// 这里钉的是**类型与 i18n 那一半** —— 投影给了字段、类型却没声明，或声明了却
// 没有文案，图标照样画不出来。
for (const field of ["pending_asks", "pending_approval", "router_ask", "router_alert", "last_error"]) {
  assert.match(
    types,
    new RegExp(`\\b${field}\\??:`),
    `KanbanTask must declare ${field} — the workspace card reads it`,
  );
}
assert.doesNotMatch(
  types,
  /aux_flags\?:/,
  "aux_flags must be gone from the task type — it retired with G-WTQ",
);
assert.doesNotMatch(
  cardRows,
  /aux_flags|has_plan|has_todos|has_task/,
  "the card must not read retired aux flags",
);
// worker ask 与 Router ask 各自有小图标、last_error 对应那个可点的红色错误图标。
// 少一条文案，那个图标就退化成一个没有含义的图形 —— 用户原话是「我都不知道什么意思」。
// 文案是 title + aria-label，两处都要有：只给 title 的话读屏用户听到的是一串乱码。
const badgeLabels = [
  ["pending_asks", "task.waitingUser"],
  ["router_ask", "task.routerAskWaiting"],
  ["last_error", "task.viewError"],
];
for (const [field, key] of badgeLabels) {
  assert.match(zh, new RegExp(`"${key}":`), `zh-CN must label the ${field} badge`);
}
assert.match(zh, /"task\.viewTaskSessionError"/, "zh-CN must label the session-error badge");
assert.match(zh, /"task\.viewError"/, "zh-CN must label the session-error details action");

// ── 7. 收尾失败：单通道 + 短文案 + 结构化清单 ────────────────────────────────
// 用户原话：「过于详细且复杂，简化文本，还重复显示两条红色报错，需要去重」。
// 三件事分别钉：
//
// 2026-10-07 第二轮：用户实测到**另一条**超长报错 —— 「合并已成功，但拆除 worktree
// 失败：<path> 里还有没提交的东西（<30 个文件拼成一句>）…工具自己留下的临时目录
// （.claude/ .omc/ .mindfs/）不用你管，那部分会自己清」。那是 worktree 里还有用户
// 没提交的东西、git 拒绝拆目录。旧写法把 strings.Join(UserChanges, "、") 拼进
// 一句话，三十个文件就是一句读不完的话。现在它是第四个类型化错误。
// 短文案在 i18n 里（卡片本身不渲染这个弹窗，App.tsx 与 WS 处理器渲染）。
assert.match(
  zh,
  /"task\.finishWorktreeDirty": "[^"]*主 checkout 有未提交改动[^"]*"/,
  "the dirty-main message must be one short sentence, not a file list",
);
assert.match(
  zh,
  /"task\.finishWorktreeDirtyHint": "[^"]*合并会覆盖[^"]*"/,
  "the hint must say what to do next — the sentence alone is not enough",
);
// 文件清单走结构化字段，不进消息。
const worktreeService = readFileSync(new URL("../src/services/task/worktree.ts", import.meta.url), "utf8");
assert.match(
  worktreeService,
  /class FinishWorktreeDirty extends Error/,
  "FinishWorktreeDirty carries the file list in a typed field",
);
assert.match(
  worktreeService,
  /readonly files: string\[\];/,
  "FinishWorktreeDirty.files is the structured list the dialog renders",
);
// 409 的两种失败必须分流到两个类型 —— 混成一个的话 UI 只能靠猜。
assert.match(
  worktreeService,
  /dirty_files[\s\S]{0,200}?FinishWorktreeDirty/,
  "a 409 with dirty_files must reject FinishWorktreeDirty, not a generic error",
);
// 第三个：worktree 里还有用户没提交的东西（合并已成功、只是目录拆不掉）。
assert.match(
  worktreeService,
  /class FinishWorktreeUserChanges extends Error/,
  "FinishWorktreeUserChanges is the fourth typed failure — the old long sentence is gone",
);
assert.match(
  worktreeService,
  /user_changes[\s\S]{0,200}?FinishWorktreeUserChanges/,
  "a 409 with user_changes must reject FinishWorktreeUserChanges, not a generic error",
);
// 短文案在 i18n 里，而且必须点明「合并已成功」—— 否则用户以为白干了一场。
assert.match(
  zh,
  /"task\.finishWorktreeUserChanges": "[^"]*合并已成功[^"]*"/,
  "the worktree-blocked message must say the merge already succeeded",
);
assert.match(
  zh,
  /"task\.finishWorktreeUserChangesHint": "[^"]*再点一次收尾[^"]*"/,
  "the hint must say what to do next",
);
// 错误码不能再张冠李戴：任务动作失败挂 file.write_failed，用户只会去查磁盘。
assert.match(
  zh,
  /"error\.task\.actionFailed": "任务操作失败"/,
  "task actions get their own error code, not file.write_failed",
);
// Toast 不再显示错误码那一行。
const toast = readFileSync(new URL("../src/components/shell/ToastContainer.tsx", import.meta.url), "utf8");
assert.doesNotMatch(
  toast,
  /error\.code &&/,
  "the toast must not render the error code — it is noise for users and was actively misleading here",
);

// ── 8. 去重规则：失败只走 HTTP，成功才广播 ──────────────────────────────────
// 这条规则在服务端（http_tasks.go 的 teardownFinishWorktree），前端这一半钉的是
// 「两条通道都在，但只有一条会响」—— WS 处理器必须能处理 dirty_files，否则异步
// 那条路的失败会退化成一句没有清单的报错。
// 2026-10-10 拆分：handleMoveKanbanTask 搬进 useTaskBoard.ts，WS 的
// task.finish_teardown 搬进 realtimeWsHandlers.ts —— 断言跟着实现走。
const taskBoard = readFileSync(new URL("../src/app/useTaskBoard.ts", import.meta.url), "utf8");
const realtime = readFileSync(new URL("../src/app/realtimeWsHandlers.ts", import.meta.url), "utf8");
// 同步那条路（点收尾 → HTTP 409）必须把文件清单带出来 —— 现在走 toast。
assert.match(
  taskBoard,
  /FinishWorktreeDirty[\s\S]{0,200}?task\.finishWorktreeDirty/,
  "the sync finish path must surface the dirty-main file list in a toast",
);
assert.match(
  realtime,
  /dirty_files/,
  "the finish_teardown WS handler must understand dirty_files — otherwise async failures lose the file list",
);
assert.match(
  realtime,
  /task\.finishWorktreeDirty/,
  "async dirty-main failures surface the same file list as synchronous ones",
);
// 异步那条路同样要认得 user_changes —— 清单丢了就只能报一句没有清单的错。
// 两条分开钉：清单字段要认得，文案键要在。合起来 toast 才带得出文件清单。
assert.match(realtime, /payload\.user_changes/, "the finish_teardown handler must read user_changes");
assert.match(
  realtime,
  /task\.finishWorktreeUserChanges/,
  "async worktree-blocked failures surface the same file list as synchronous ones",
);
// begin-finish 的 409 也要还原成类型化错误（③.5 分支的清场是同步做的）。
// 两条分开钉：函数体里要认得 user_changes，也要抛对应的类型。
assert.match(
  worktreeService,
  /export async function beginTaskFinishWorktree[\s\S]{0,1200}?user_changes/,
  "beginTaskFinishWorktree must read user_changes from the 409 payload",
);
assert.match(
  worktreeService,
  /export async function beginTaskFinishWorktree[\s\S]{0,1400}?throw new FinishWorktreeUserChanges/,
  "beginTaskFinishWorktree must convert its 409 into typed errors too — otherwise the file list is lost",
);

// ── 9. 图标键间距只有一条（卡片与详情 header 同源） ─────────────────────────
// 上一轮把两处按钮统一成同一套外观时，间距写的是 gap 0；22px 的透明底盒子挨在
// 一起时图标只剩盒内留白，视觉上挤成一坨。间距收成一条常量，两处各写一个数字
// 就是下一次漂移的起点。
const detailPanel = readFileSync(new URL("../src/components/task/TaskDetailPanel.tsx", import.meta.url), "utf8");
const taskStyles = readFileSync(new URL("../src/components/task/taskStyles.ts", import.meta.url), "utf8");
assert.match(taskStyles, /export const TASK_CONTROL_GAP = 4;/, "键间距只有一份定义");
assert.match(detailPanel, /gap: TASK_CONTROL_GAP/, "详情 header 用共享间距");
assert.match(cardRows, /gap: TASK_CONTROL_GAP/, "卡片动作行用同一条间距（工作台卡同源）");
assert.match(taskStyles, /flexShrink: 0/, "22px 盒子不随容器收缩：加间距后窄卡上也不许被压窄");
assert.match(
  finishButton,
  /taskActionIconStyle\("success"\)/,
  "收尾键与其它动作键同一套外观（含 flexShrink），不再走裸的卡片图标样式",
);
// 三处间距（动作键之间 / 动作键与关闭键 / 编辑键与任务名）走同一条常量；
// 标题槽里除了名字与编辑键没有别的控件，所以整槽取它不会波及别处。
assert.match(detailPanel, /gap: TASK_CONTROL_GAP, minWidth: 0, maxWidth: "100%", flexWrap: "nowrap"/, "名字与编辑键同源");
assert.match(detailPanel, /headerRightGap=\{TASK_CONTROL_GAP\}/, "动作键与关闭键同源");
assert.doesNotMatch(detailPanel, /gap: "8px"/, "详情 header 里不再有第二种图标间距");
assert.match(detailPanel, /title=\{action\.label\}/);
assert.match(detailPanel, /aria-label=\{action\.label\}/);
});
