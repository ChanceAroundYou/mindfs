import assert from "node:assert/strict";
import { test } from "vitest";
import {
  activitySortTime,
  applyActivityCreated,
  applyActivityUpdated,
  sortTaskActivities,
} from "../src/shared/activityModel.ts";

// ── 活动流排序合同：服务端顺序 = 实时顺序 = 刷新后顺序 ────────────────────
// 已完成回复按 completed_at 落位；摘要/正文的异步更新只改内容，不能再移动位置。
const at = (minute) => new Date(Date.UTC(2026, 11, 4, 10, minute)).toISOString();

const user = {
  id: "user-1",
  type: "user_message",
  role: "user",
  status: "completed",
  body: "开始",
  created_at: at(0),
};
const reply = {
  id: "reply-1",
  type: "agent_reply",
  role: "agent",
  status: "running",
  body: "",
  created_at: at(1),
};
const question = {
  id: "question-1",
  type: "question",
  role: "agent",
  status: "waiting_user",
  body: "选哪个",
  created_at: at(2),
};
const completedReply = {
  ...reply,
  status: "completed",
  body: "结果",
  completed_at: at(3),
};

test("live event stream and full reload produce the same order", () => {
  let live = [];
  live = applyActivityCreated(live, user);
  live = applyActivityCreated(live, reply);
  live = applyActivityCreated(live, question);
  live = applyActivityUpdated(live, "reply-1", {
    status: "completed",
    body: "结果",
    completed_at: at(3),
  });
  live = sortTaskActivities(live);

  const reload = sortTaskActivities([question, completedReply, user]);

  assert.deepEqual(
    live.map((activity) => activity.id),
    ["user-1", "reply-1", "question-1"],
  );
  assert.deepEqual(
    reload.map((activity) => activity.id),
    live.map((activity) => activity.id),
  );
});

test("summary landing does not move a completed reply", () => {
  let list = sortTaskActivities([user, question, completedReply]);
  list = applyActivityUpdated(list, "reply-1", { summary: "压缩摘要" });
  list = sortTaskActivities(list);
  assert.deepEqual(
    list.map((activity) => activity.id),
    ["user-1", "reply-1", "question-1"],
  );
});

test("open prompts sink to the bottom, closed ones keep their slot", () => {
  const gate = {
    id: "gate-1",
    type: "human_gate",
    role: "agent",
    status: "waiting_user",
    created_at: at(1),
  };
  const closed = { ...question, status: "completed", completed_at: at(5) };
  const list = sortTaskActivities([gate, closed, completedReply, user]);
  assert.deepEqual(
    list.map((activity) => activity.id),
    ["user-1", "question-1", "reply-1", "gate-1"],
  );
});

test("completed reply without completed_at falls back to created_at", () => {
  const legacy = { ...reply, status: "completed", body: "结果" };
  const list = sortTaskActivities([question, legacy, user]);
  assert.deepEqual(
    list.map((activity) => activity.id),
    ["user-1", "reply-1", "question-1"],
  );
});

test("activitySortTime only prefers completed_at for completed agent replies", () => {
  assert.equal(Date.parse(at(3)), activitySortTime(completedReply));
  assert.equal(Date.parse(at(1)), activitySortTime(reply));
  // 提问卡即使带 completed_at 也按创建时间排，避免改变既有时间线语义。
  assert.equal(
    Date.parse(at(2)),
    activitySortTime({ ...question, completed_at: at(5) }),
  );
});

// ── 段落级钉底：等待卡只沉到所属消息段落的末尾，不越出该段落 ──────────────
// 场景 1：卡在段尾（同段解释在前）；场景 2：后续新段落把卡顶上去。

test("waiting question sinks to the end of its own segment, not the whole flow", () => {
  // 提问卡复用回合占位行：created_at 在回合开始，比同段解释更早。
  const routedQuestion = { ...question, reply_to_id: "user-1", ordinal: 1 };
  const laterExplanation = {
    id: "reply-2",
    type: "agent_reply",
    role: "agent",
    status: "completed",
    body: "同段的后续解释",
    reply_to_id: "user-1",
    ordinal: 2,
    created_at: at(2),
    completed_at: at(4),
  };
  // 后续新段落：另一条留言与它的回复，时间都晚于提问卡。
  const nextUser = { ...user, id: "user-2", body: "继续", created_at: at(5) };
  const nextReply = {
    ...completedReply,
    id: "reply-3",
    reply_to_id: "user-2",
    created_at: at(5),
    completed_at: at(6),
  };

  const list = sortTaskActivities([user, routedQuestion, laterExplanation, nextUser, nextReply]);
  assert.deepEqual(
    list.map((activity) => activity.id),
    // 提问卡钉到所属段落（reply_to_id=user-1）的末尾，落在同段解释之后；
    // 不再穿越到 user-2 段落之后沉在全流底部。
    ["user-1", "reply-2", "question-1", "user-2", "reply-3"],
  );
});

test("gate pinned to its run segment keeps later segments below it", () => {
  const routedGate = {
    id: "gate-2",
    type: "human_gate",
    role: "system",
    status: "waiting_user",
    runflow_id: "run-1",
    created_at: at(1),
  };
  const runReply = {
    ...completedReply,
    id: "reply-4",
    runflow_id: "run-1",
    created_at: at(1),
    completed_at: at(3),
  };
  const laterUser = { ...user, id: "user-2", body: "继续", created_at: at(4) };

  const list = sortTaskActivities([user, routedGate, runReply, laterUser]);
  assert.deepEqual(
    list.map((activity) => activity.id),
    ["user-1", "reply-4", "gate-2", "user-2"],
  );
});

test("segment pin survives reload: live stream and full fetch agree", () => {
  const routedQuestion = { ...question, reply_to_id: "user-1" };
  const laterExplanation = {
    id: "reply-2",
    type: "agent_reply",
    role: "agent",
    status: "completed",
    body: "同段的后续解释",
    reply_to_id: "user-1",
    created_at: at(2),
    completed_at: at(4),
  };
  const live = sortTaskActivities([user, routedQuestion, laterExplanation]);
  // 服务端粗排序把 waiting 卡沉底，但前端整表重排后必须与实时流同序。
  const reload = sortTaskActivities([user, laterExplanation, routedQuestion]);
  assert.deepEqual(
    live.map((activity) => activity.id),
    reload.map((activity) => activity.id),
  );
  assert.deepEqual(live.map((activity) => activity.id), ["user-1", "reply-2", "question-1"]);
});