import assert from "node:assert/strict";
import { test } from "vitest";
import { defaultTaskName, taskTitleFromPrompt, taskTitleUnits } from "../src/app/appTask.ts";

test("condenses the first request instead of cutting its prefix", () => {
  assert.equal(
    taskTitleFromPrompt("加上workflow级的展开收起，若有多个则默认只展开最新的，改完后落地前端"),
    "workflow展开收起",
  );
  assert.equal(
    taskTitleFromPrompt("请帮我把工作台的任务详情页底部的执行记录改成按工作流折叠展示"),
    "工作流折叠展示",
  );
  assert.equal(
    taskTitleFromPrompt("麻烦帮我实现workflow列表的展开收起功能，若有多个则默认只展开最新的，改完后落地前端"),
    "workflow列表展开收起功能",
  );
});

test("skips fences, markdown markers, tokens and greetings", () => {
  assert.equal(
    taskTitleFromPrompt("```ts\nconst x = 1;\n```\n## [file: web/src/app.ts] 修复登录按钮\n\n详情"),
    "修复登录按钮",
  );
  assert.equal(taskTitleFromPrompt("你好\n帮我修复登录按钮"), "修复登录按钮");
});

test("long names are condensed to at most 10 units, without a prefix ellipsis", () => {
  const title = taskTitleFromPrompt("一二三四五六七八九十一二三四五六七八九十一二三四五六七八九十后续");
  assert.equal(title, "一二三四五六七八九十");
  assert.equal(taskTitleUnits(title), 10);

  // 有语义边界时从边界之后概括，而不是把「登录页」切成「跳回登」。
  assert.equal(
    taskTitleFromPrompt("修复用户登录后偶发跳回登录页的问题，需要检查 token 刷新时序"),
    "偶发跳回登录页问题",
  );
  assert.equal(
    taskTitleFromPrompt("能不能把导出按钮挪到工具栏右侧，并且加一个快捷键"),
    "导出按钮工具栏右侧",
  );

  const mixed = taskTitleFromPrompt(
    "请帮我检查worktree加上workflow级的展开收起之后默认只展开最新的那一轮并且还要记得落地到前端运行实例",
  );
  assert.ok(taskTitleUnits(mixed) <= 10, `expected <=10 units, got ${taskTitleUnits(mixed)}: ${mixed}`);
  assert.doesNotMatch(mixed, /…$/u, "condensed titles do not end with a truncation marker");
});

test("falls back to the compact timestamp only without usable text", () => {
  const now = new Date();
  assert.equal(defaultTaskName("任务", "修复登录按钮", now), "修复登录按钮");
  assert.match(defaultTaskName("任务", "", now), /^任务 /);
  assert.equal(
    defaultTaskName("任务", "```ts\nconst x = 1;\n```", now),
    defaultTaskName("任务", "", now),
  );
});