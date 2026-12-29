import assert from "node:assert/strict";
import { test } from "vitest";
import fs from "./source-map-fs.mjs";
import path from "node:path";

// worktree 徽标的三种状态 + 收尾流程的整条反馈链。
//
// 徽标说的是「**现在**有没有 worktree」，不是「当初要不要建树」：create_worktree
// 是创建时的配置，永久 true，收尾之后一点没变 —— 光看它会让收完尾的任务照样显示
// 「有 worktree」。判据是**目录在不在**（path 被清空，或 path 还在而目录已被删）。
//
// 曾经有第五档 missing（开过、目录被删了，红色警报）。2026-10-05 删掉：目录消失
// 是「已收尾」的金标准 —— 没有目录就既没有树可执行、也没有树可拆，红色警报承诺的
// 「点重建恢复后再执行」在收完尾的任务上根本无从兑现，实测 14 个历史任务全挂这个。

const root = path.resolve(import.meta.dirname, "..");
const card = fs.readFileSync(path.join(root, "src/components/TaskCardRows.tsx"), "utf8");
const icons = fs.readFileSync(path.join(root, "src/components/task/taskIcons.tsx"), "utf8");
const app = fs.readFileSync(path.join(root, "src/App.tsx"), "utf8");
const realtime = fs.readFileSync(path.join(root, "src/app/useRealtimeEvents.ts"), "utf8");
const zh = fs.readFileSync(path.join(root, "src/i18n/locales/zh-CN.ts"), "utf8");
const en = fs.readFileSync(path.join(root, "src/i18n/locales/en-US.ts"), "utf8");

// 直接跑组件里那段判据，不抄一份：抄一份的话，组件改了测试照样绿 —— 那样这个
// 测试钉住的就只是「我自己写的那段逻辑对」，不是「界面显示的对」。
//
// 取的是**整条派生链的源码**（worktreeEnabled 到 worktreeTagState），不是只取最后
// 那个表达式：worktreeBuilt / worktreeGone 的判据本身就是要验的东西（它带着
// worktree_built 守卫，少一行就等于没验）。中间那几行注释也一并带上 —— new Function
// 只吃语句不吃注释，抄注释不影响执行，但抄错了行号会立刻炸，正好当场发现。
const stateBlock = card.match(
  /const worktreeEnabled = [\s\S]*?const worktreeTagState: WorktreeTagState = ([\s\S]*?);\n/,
);
assert.ok(stateBlock, "the card must contain a worktreeTagState derivation");
// 那行带 TS 类型标注（`const x: T = …`），new Function 只吃 JS，剥掉标注。
// 剥完必须真的少了一行 —— 否则将来有人改了声明写法，这里就成了静默失效的 replace。
const stateBlockJS = stateBlock[0].replace(/const worktreeTagState: WorktreeTagState =/, "const worktreeTagState =");
assert.notEqual(stateBlockJS, stateBlock[0], "the WorktreeTagState type annotation should have been stripped");
// 徽标不再依赖「收尾段是否在跑」—— 收尾是后台回合，不是阶段。
const badgeState = new Function(
  "task",
  [
    "const isTerminalKanbanTask = (t) => t.status === 'success' || t.status === 'fail' || t.status === 'cancelled';",
    "const terminal = isTerminalKanbanTask(task);",
    stateBlockJS,
    "return worktreeTagState;",
  ].join("\n"),
);

test("a finished worktree stops claiming to be enabled", () => {
  // 真机收尾后的形状：create_worktree 还是 true，path 被清空，且**确实建过树**。
  assert.equal(badgeState({ create_worktree: true, worktree_path: "", worktree_built: true }), "finished");
});

test("a live worktree is the only thing that reads as enabled", () => {
  assert.equal(badgeState({ create_worktree: true, worktree_path: "/x/.worktree/t1" }), "enabled");
});

// **目录消失是金标准**（2026-10-05 用户裁定）：不管字段标着什么、不管任务在哪个
// 状态，没有目录就既没有树可执行、也没有树可拆，读「已收尾」比读「红色失效」诚实。
// 以前这里把「建过但目录被删」判成红色的 missing，实测 14 个早已收完尾的历史任务
// 全是这个形状 —— 挂着一个没人能兑现的红色警报。
test("a deleted worktree reads as finished, whatever the status says", () => {
  for (const status of ["success", "fail", "cancelled", "waiting_user", "running", "pending"]) {
    assert.equal(
      badgeState({ create_worktree: true, worktree_path: "/x/.worktree/t1", worktree_missing: true, status }),
      "finished",
      `${status} + 目录不在 = 已收尾`,
    );
  }
  // path 被清掉（收尾第 4 步 ClearWorktreeRefs 干的事）同理 —— 但必须带着
  // worktree_built：服务端只在 path 非空时才派生 worktree_missing，所以
  // 「path 空 + missing」这个组合根本不会出现，前端按「没建过」读是对的。
  assert.equal(
    badgeState({ create_worktree: true, worktree_path: "", worktree_built: true, worktree_missing: true }),
    "finished",
  );
});

// 「path 为空」不等于「收过尾」—— 它同时也是「还没建」的样子：任务刚建出来、或首段
// 还是 user 段时，worktree 本来就没建，路径当然为空。没有 worktree_built，这两种
// 会被合成一档，一个刚开始的任务直接显示「已收尾」。
//
// 注意这条断言**不**覆盖「归属被 repoint 清掉」那组形状：清完之后
// （path 空 + 建过 + 目录还在）与真收完的形状完全一样，前端无从分辨。让那组形状
// 根本不出现是服务端的事（repoint 不再清任务归属，见 session_repoint.go 与
// worktree_finish_stage_test.go 的 AST 断言），靠多加一个前端字段是补不回来的。
test("a worktree that was never built is not a finished one", () => {
  assert.notEqual(
    badgeState({ create_worktree: true, worktree_path: "" }),
    "finished",
    "a task that has not built its worktree yet must not claim to be finished",
  );
  // 连 worktree_built 都没有、path 也没有 → 橙色禁止符那一档，不是「已收尾」。
  assert.equal(badgeState({ create_worktree: true, worktree_path: "" }), "none");
});

// 终态任务挂红色 missing 是 2026-10-01 实测的第二个 bug：14 个早已收完尾、目录已删的
// 历史任务全在飘红。红色那档的文案承诺「点『重建 worktree』恢复后再执行」，而重建
// 按钮只对未结束的任务显示（TaskCardRows 的 !terminal 那道门）—— 于是警报指向一个
// 界面故意不给的动作。终态的活已经干完，它的 worktree 不可能还有活要干，目录不在
// 是收尾之后的正常状态，该读「已收尾」。
test("a finished task never wears the red missing badge", () => {
  const finishedButTornDown = {
    create_worktree: true,
    worktree_path: "/x/.worktree/t22",
    worktree_missing: true,
    worktree_built: true,
    status: "success",
  };
  assert.equal(badgeState(finishedButTornDown), "finished", "a completed task whose worktree is gone must not be reported as broken");
  for (const status of ["fail", "cancelled"]) {
    assert.equal(badgeState({ ...finishedButTornDown, status }), "finished", `${status} tasks must not be reported as broken either`);
  }
  // 未结束的任务同理：目录不在就是不在，与状态无关（见上一条）。
  assert.equal(badgeState({ ...finishedButTornDown, status: "waiting_user" }), "finished");
  assert.equal(badgeState({ ...finishedButTornDown, status: "running" }), "finished");
});

// 终态**不等于**目录被拆了。这条钉的是「已收尾」不能只看 status：徽标的文案逐字是
// 「活已并回主干，目录已拆」，目录明明还在却这么说，是另一句谎话。failed / cancelled
// 尤其危险 —— 终态只说明活停了，从来不说明收尾跑过。
test("a terminal task whose worktree is still on disk is not 'finished'", () => {
  const stillThere = {
    create_worktree: true,
    worktree_path: "/x/.worktree/t9",
    worktree_missing: false,
    worktree_built: true,
    status: "fail",
  };
  assert.notEqual(badgeState(stillThere), "finished", "a failed task with a live worktree must not claim the directory was torn down");
  assert.equal(badgeState(stillThere), "enabled", "the directory is still there — say so");
  // success 同理：状态终结不等于收尾流程跑过。
  assert.notEqual(badgeState({ ...stillThere, status: "success" }), "finished");
  // 目录被删 + 终态才是「已收尾」那档（上一条已验）。
  assert.equal(badgeState({ ...stillThere, worktree_missing: true }), "finished");
});

test("a task that never asked for a worktree is still 'none'", () => {
  assert.equal(badgeState({ create_worktree: false, worktree_path: "" }), "none");
  assert.equal(badgeState({ create_worktree: false, worktree_path: "/x/.worktree/t1" }), "none");
});

// 「建过但目录还在收尾中」不单列一档：收尾是后台回合，任务状态会显示 running，
// 徽标只回答「此刻有没有树」——目录还在就是 enabled，拆掉才是 finished。
test("a worktree being torn down still reads by the directory, not by the flow", () => {
  assert.equal(
    badgeState({ create_worktree: true, worktree_path: "/x/.worktree/t1", status: "running" }),
    "enabled",
  );
});

// 上面的函数是从组件源码跑出来的，跑对了不代表组件真的用了它 —— 把这点也钉上。
// 判据顺序：目录不在先判（金标准，与状态无关），然后 enabled / none 两档。
assert.match(
  card,
  /const worktreeTagState: WorktreeTagState = worktreeGone\s*\n\s*\? "finished"\s*\n\s*: hasWorktreePath\s*\n\s*\? "enabled"\s*\n\s*: "none"/,
  "the card must derive a three-state badge from the directory itself",
);
assert.match(card, /<TaskWorktreeIcon state=\{worktreeTagState\} label=\{worktreeTagTitle\}/, "the tag must be styled by that state");
assert.doesNotMatch(
  card,
  /style=\{taskWorktreeTagStyle\(worktreeEnabled, worktreeMissing\)\}/,
  "styling must not still key on create_worktree — that is the bug being fixed",
);
// 「建过」必须真的判过：没有 worktree_built，「path 为空」同时命中「还没建」和
// 「收完尾」，一个刚开始的任务会直接显示「已收尾」。
assert.match(
  card,
  /const worktreeBuilt = worktreeEnabled && \(task\.worktree_built === true \|\| hasWorktreePath\)/,
  "recognising a built worktree must require that one was actually built — without worktree_built, \"path cleared\" also matches \"never built\" and a live worktree gets reported as torn down",
);
// 目录消失是金标准：worktreeMissing 必须并进「已收尾」那一档，不许单列红色。
assert.match(
  card,
  /const worktreeGone = worktreeBuilt && \(!hasWorktreePath \|\| worktreeMissing\)/,
  "a deleted worktree must read as finished — the directory being gone is the gold standard",
);
assert.doesNotMatch(card, /worktreeTagState === "missing"/, "the red missing state must be gone");
// 三档都要有各自的颜色，不能并档。
assert.match(icons, /export type WorktreeTagState = "enabled" \| "finished" \| "none"/);
for (const tone of ["var(--text-secondary)", "var(--status-ok-text)", "var(--status-warn-text)"]) {
  assert.ok(icons.includes(tone), `missing tone ${tone}: finished/disabled must not share a colour`);
}
// 收尾进行中徽标不换文字、不加动效（2026-10-07 用户要求去掉脉冲）：它只回答
// 「此刻有没有树」。加回脉冲动画就等于又把「看着在动」当成了信号。
assert.doesNotMatch(
  icons.slice(icons.indexOf("export function taskWorktreeTagStyle")),
  /animation: finishing/,
  "the worktree badge must not pulse",
);
assert.doesNotMatch(card, /task\.worktreeFinishing(?:Label|Title)/, "the finishing badge text must be gone");

// 收尾进行中，按钮**照样可点**（2026-10-05）：那正是「agent 那半已经做完、只差机械
// 清场」的时刻，再点一次后端会直接清场。换成转圈等于把唯一的出路藏起来，任务就此
// 永远转下去 —— 用户实测的「收尾一直转、点不动、也结束不了」就是这个形状。
assert.doesNotMatch(card, /TaskQueuedSpinnerIcon/, "the card must not keep a spinner import for a state that no longer renders one");
// 判据只剩 worktree 三态（2026-10-07）：「有 agent 段」那条去掉了 —— 它会让
// 「有 worktree 但没有 agent 段」的任务永远拿不到收尾键，而那种任务恰恰最需要它。
// 2026-11-22 起该判据只写在 taskCardActions.ts：卡片与详情图标行同源，避免一边改一边忘。
const cardActions = fs.readFileSync(path.join(root, "src/components/task/taskCardActions.ts"), "utf8");
assert.match(
  card,
  /const buttons = taskActionButtons\(task\);/,
  "the card must render the shared action list (finish included)",
);
assert.match(
  cardActions,
  /return task\.create_worktree === true && !!task\.worktree_path && task\.worktree_missing !== true;/,
  "the finish gate is still worktree liveness only",
);
assert.match(cardActions, /if \(canFinishWorktree\(task\)\) actions\.push\("finish-worktree"\);/, "the gate feeds the shared list");

// 收尾完成必须有回执。清场跑在服务端的 goroutine 里，没有任何 HTTP 响应会回来，
// 界面唯一知道结果的途径就是这条 WS 推送 —— 不接等于收尾「点了没反应」。
const teardownHandler = realtime.slice(
  realtime.indexOf('"task.finish_teardown"'),
  realtime.indexOf('"session.meta.updated"'),
);
assert.ok(teardownHandler.length > 0, "the teardown receipt must be handled");
assert.match(teardownHandler, /severity: "info"/, "a clean finish must toast in the non-red info style");
assert.match(teardownHandler, /severity: "error"/, "a failed teardown must toast as an error, not silently vanish");
// 成功要报「到底做了什么」，不只是「做完了」：分支没删掉看着像「不用删」。
for (const field of ["worktree_removed", "branch_deleted"]) {
  assert.ok(teardownHandler.includes(`result?.${field}`), `the success receipt must report ${field}`);
}
assert.match(teardownHandler, /result\?\.branch_skip_reason/, "a skipped branch delete needs its own message");
// 合并冲突要列出文件：仓库停在 MERGE_HEAD，得让用户知道是哪几个。
// 按产品决定不再弹打断式模态框 —— 改用轻量 toast 承载「标题 + 文件清单」。
assert.match(
  teardownHandler,
  /reportTaskNotice\([\s\S]{0,160}?task\.finishWorktreeConflict[\s\S]{0,160}?conflicts/,
  "a merge conflict must surface the file list via toast, not a blocking modal",
);

// 按产品决定：收尾不再弹模态确认，点击即开始（结论走 toast / WS 回执）。
const finishBranch = app.slice(app.indexOf('action === "finish-worktree"'), app.indexOf('action === "rebuild-worktree"'));
assert.ok(finishBranch.length > 0, "the finish-worktree branch must exist");
assert.doesNotMatch(
  finishBranch,
  /confirmDialog\(/,
  "finish must fire directly, no blocking confirm modal",
);
assert.match(
  finishBranch,
  /beginTaskFinishWorktree\(rootId, task\.id, nodeId\)/,
  "the button must start the staged finish, not the old one-shot teardown",
);
assert.doesNotMatch(
  finishBranch,
  /finishTaskWorktree\(/,
  "the card must no longer call the one-shot teardown — cleanup now follows the finish stage",
);

// 新增的文案两边都要有，且 key 集合不能漂。
for (const key of [
  "task.finishWorktreeRemoved",
  "task.finishWorktreeBranchDeleted",
  "task.worktreeFinishedTitle",
  "task.worktreeFinishedLabel",
  "task.finishWorktreeStarted",
  "task.finishWorktreeSessionRunning",
]) {
  assert.match(zh, new RegExp(`"${key.replace(/\./g, "\\.")}":`), `zh-CN must define ${key}`);
  assert.match(en, new RegExp(`"${key.replace(/\./g, "\\.")}":`), `en-US must define ${key}`);
}
const keysOf = (src) => new Set([...src.matchAll(/"(task\.(?:finishWorktree|worktree)[A-Za-z]*)":/g)].map((m) => m[1]));
assert.deepEqual([...keysOf(zh)].sort(), [...keysOf(en)].sort(), "zh-CN and en-US must not drift on these keys");

console.log("worktree-badge.test.mjs: OK");

test("Worktree 的三态标签和开关共用主题色胶囊，标签含边框不超过会话行的 14px", async () => {
  const { taskWorktreeTagStyle, worktreePillStyle } = await import("../src/components/task/taskStyles.ts");
  const colors = new Set();
  for (const state of ["enabled", "finished", "none"]) {
    const tag = taskWorktreeTagStyle(state);
    assert.match(tag.border, /^1px solid /);
    assert.match(tag.background, /color-mix/);
    assert.ok(parseInt(tag.borderRadius) >= 4);
    assert.equal(parseInt(tag.lineHeight) + 2, 14);
    assert.match(tag.color, /var\(--/);
    colors.add(tag.color);
    const pill = worktreePillStyle(state);
    for (const name of ["background", "color", "border", "borderRadius"]) assert.equal(tag[name], pill[name]);
  }
  assert.equal(colors.size, 3);
});
