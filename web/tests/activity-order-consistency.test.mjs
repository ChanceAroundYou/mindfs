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