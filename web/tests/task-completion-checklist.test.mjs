import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider, translateNow } from "../src/i18n/index.tsx";
import { TaskCompletionChecklist } from "../src/components/task/TaskCompletionChecklist.tsx";
import { TaskCompletionEntry } from "../src/components/task/TaskCompletionEntry.tsx";
import {
  completionRows,
  completionStatusKey,
  completionVerdictKey,
} from "../src/components/task/taskCompletionModel.ts";

// 完成证据：只读区域，展示状态词与复核结论，不提供任何操作。
// 2026-11-25 起默认收起在「完成证据」胶囊里，不再常驻展开；
// 2026-12-10 起逐条缺口也下线（用户：「这些内容也没必要呈现」）。

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

const blocked = {
  present: true,
  status: "blocked",
  passed: false,
  items: [
    { index: 0, id: "build-done", label: "构建通过", kind: "node_output", pass: false, detail: "节点没有产出 build 键" },
    { index: 1, id: "all-done", label: "全部节点收尾", kind: "all_nodes_terminal", pass: true, detail: "" },
  ],
  repairs_used: 1,
  repairs_max: 2,
  verifier_verdict: "",
  updated_at: "2026-11-21T02:00:00Z",
};

const render = (completion) =>
  renderToString(
    React.createElement(I18nProvider, null, React.createElement(TaskCompletionChecklist, { completion })),
  );

const renderEntry = (props) =>
  renderToString(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(TaskCompletionEntry, { loaded: true, loading: false, error: "", open: true, ...props }),
    ),
  );

test("numbered rows keep the report order and fall back to the id label", () => {
  const rows = completionRows(blocked);
  assert.equal(rows.length, 2);
  assert.equal(rows[0].number, 1);
  assert.equal(rows[1].number, 2);
  assert.equal(rows[0].pass, false);
  assert.equal(rows[0].detail, "节点没有产出 build 键");
  const unlabeled = completionRows({
    ...blocked,
    items: [{ index: 0, id: "file_exists:README.md", label: "", kind: "file_exists", pass: false, detail: "" }],
  });
  assert.equal(unlabeled[0].label, "file_exists:README.md");
});

test("verifier verdicts are labelled and unknown statuses stay honest", () => {
  assert.equal(completionVerdictKey("pass"), "task.completion.verdict.pass");
  assert.equal(completionVerdictKey("uncertain"), "task.completion.verdict.uncertain");
  assert.equal(completionVerdictKey(""), null);
  assert.equal(completionVerdictKey("made-up"), null);
  assert.equal(completionStatusKey("verifying"), "task.completion.status.verifying");
  assert.equal(completionStatusKey("weird"), null);
});

// 2026-12-10 用户截图：「这些内容也没必要呈现」—— 逐条缺口从展示层下线，
// 只留状态词。数据仍在快照里（completionRows 照旧可用），这里只钉展示层。
test("checklist shows the status word and does not list gaps", () => {
  assert.equal(render(null), "");
  const html = render(blocked);
  assert.ok(html.includes(translateNow("task.completion.status.blocked")), "状态词仍在");
  assert.doesNotMatch(html, /构建通过/, "缺口标签不再列出");
  assert.doesNotMatch(html, /节点没有产出 build 键/, "缺口明细不再列出");
  assert.doesNotMatch(html, /task-completion-items/, "清单容器应当整块消失");
  assert.doesNotMatch(html, /<li/, "不再有逐条列表");
  assert.ok(!html.includes("1 / 2"), "repairs budget is an internal detail and stays out of the UI");
  assert.ok(!html.includes(translateNow("task.completion.modelVerdict")), "a contract failure is not a model verdict");
});

// 截图原文（2026-12-10）：8 个节点没有执行记录时，首项 detail 会拼出整串节点名。
// 这类内容同样不该进入 DOM。
test("screenshot gaps never reach the DOM", () => {
  const html = render({
    ...blocked,
    items: [
      {
        index: 0,
        id: "concluded",
        label: "结论齐全",
        kind: "all_nodes_concluded",
        pass: false,
        detail: "这些节点还没有结论: distribution, calibration, observation_contract",
      },
      { index: 1, id: "n1", label: "节点没有执行记录", kind: "node_output", pass: false, detail: "smoke_queue" },
    ],
  });
  assert.doesNotMatch(html, /这些节点还没有结论/);
  assert.doesNotMatch(html, /节点没有执行记录/);
});

test("all-passed says so again; the needs-confirmation tag is gone", () => {
  const passed = render({
    ...blocked,
    status: "completed",
    passed: true,
    items: [{ index: 0, id: "ok", label: "构建通过", kind: "node_output", pass: true, detail: "" }],
  });
  assert.ok(passed.includes(translateNow("task.completion.allPassed")), "全通过时仍要有一句明确的结论");
  assert.doesNotMatch(passed, /构建通过/, "全通过时不列条目");

  // 「只能由人确认」那一档已从完成门砍掉（2026-12-17）：后端不再给 needs_user，
  // 界面也不再画「待确认」标签 —— 那个标签正是「莫名其妙拦住」里看不懂的一环。
  const needsUser = render({ ...blocked, status: "needs_you", needs_user: true });
  assert.ok(!needsUser.includes("task-completion-needs-user"), "条目级待确认标签已删");
  assert.ok(needsUser.includes(translateNow("task.completion.status.needsYou")),
    "存量 needs_you 记录仍显示状态文案");
});

test("the entry stays collapsed until the capsule is opened, and only exists with a record", () => {
  assert.equal(renderEntry({ completion: blocked, open: false }), "", "collapsed: nothing rendered below the capsules");
  assert.equal(renderEntry({ completion: null }), "", "no completion record: no panel");
  assert.equal(renderEntry({ completion: { ...blocked, present: false } }), "", "present=false: no panel");
  assert.equal(renderEntry({ completion: blocked, loaded: false }), "", "not loaded yet: no panel");
  const html = renderEntry({ completion: blocked });
  assert.match(html, /data-testid="task-completion-entry"/);
  assert.ok(html.includes(translateNow("task.completion.status.blocked")));
  assert.doesNotMatch(html, /构建通过/, "展开后也不再铺验收项");
});

test("a verifier verdict is rendered with the model-judgement label", () => {
  const html = render({ ...blocked, status: "completed", verifier_verdict: "pass" });
  assert.ok(html.includes(translateNow("task.completion.modelVerdict")), "verifier output must be marked as a model judgement");
  assert.ok(html.includes(translateNow("task.completion.verdict.pass")), "the verdict itself is shown");
});

test("the entry fetches through services with the node id and stays out of the view layer", () => {
  const service = read("../src/services/task/taskCompletion.ts");
  assert.match(service, /appURL\(/, "requests must go through appURL");
  assert.match(service, /\/completion/, "requests must hit the completion endpoint");
  assert.match(service, /params, nodeId\)/, "requests must pass the node id to appURL (cross-node rule)");

  const checklist = read("../src/components/task/TaskCompletionChecklist.tsx");
  assert.doesNotMatch(checklist, /services\//, "view layer must not import services");

  const inspect = read("../src/components/task/TaskInspectEntries.tsx");
  assert.match(inspect, /useTaskCompletion\(rootId, taskId, nodeId, refreshKey\)/, "the capsule row fetches the record itself");
  assert.doesNotMatch(inspect, /completion-toggle/, "完成证据不再单独占胶囊（2026-12-04 并入执行详情）");
  assert.match(inspect, /<TaskCompletionEntry/, "the panel is rendered by the capsule row");
  assert.match(
    inspect,
    /open=\{openSection === "run"\}/,
    "完成证据跟随执行详情展开，而不是自成一个互斥区块",
  );

  const panel = read("../src/components/task/TaskDetailPanel.tsx");
  assert.match(panel, /<TaskInspectEntries/, "the capsule row must be mounted in the task detail panel");
  assert.doesNotMatch(
    panel,
    /<TaskCompletionEntry/,
    "完成证据 不许再单独挂在胶囊行下面：那会把详情页底部铺成一墙验收项",
  );
});
