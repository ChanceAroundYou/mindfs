import assert from "node:assert/strict";
import { test } from "vitest";
import { defaultTaskName, taskTitleFromPrompt } from "../src/app/appTask.ts";

test("derives the task title from the first request clause", () => {
  assert.equal(
    taskTitleFromPrompt("加上workflow级的展开收起，若有多个则默认只展开最新的，改完后落地前端"),
    "加上workflow级的展开收起",
  );
});

test("skips fences, markdown markers, tokens and greetings", () => {
  assert.equal(
    taskTitleFromPrompt("```ts\nconst x = 1;\n```\n## [file: web/src/app.ts] 修复登录按钮\n\n详情"),
    "修复登录按钮",
  );
  assert.equal(taskTitleFromPrompt("你好\n帮我修复登录按钮"), "帮我修复登录按钮");
});

test("caps long titles", () => {
  const title = taskTitleFromPrompt("一二三四五六七八九十一二三四五六七八九十一二三四五六七八九十后续");
  assert.equal(Array.from(title).length, 31);
  assert.ok(title.endsWith("…"));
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