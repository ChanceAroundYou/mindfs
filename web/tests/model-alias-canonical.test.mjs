import assert from "node:assert/strict";
import { test } from "vitest";

const {
  resolveClaudeBaseAlias,
  with1MSuffix,
  modelBaseForAgent,
  canonicalModelForAgent,
} = await import("../src/components/action/modelUtils.ts");
const { claudeModelBase } = await import(
  "../src/components/agent/agentSelectorUtils.ts"
);

// 2026-12-09：短别名 of/op/os/ok 只作为输入兼容，前端发往服务端的 model
// 必须是全名。长上下文只能在全名后补 [1m]。
test("Claude 家族模型统一输出全名", () => {
  assert.equal(resolveClaudeBaseAlias("os"), "sonnet");
  assert.equal(resolveClaudeBaseAlias("ok"), "haiku");
  assert.equal(resolveClaudeBaseAlias("op"), "opus");
  assert.equal(resolveClaudeBaseAlias("of"), "fable");
  assert.equal(resolveClaudeBaseAlias("sonnet"), "sonnet");
  assert.equal(claudeModelBase("os"), "sonnet");
  assert.equal(claudeModelBase("of"), "fable");
  assert.equal(modelBaseForAgent("claude", "haiku"), "haiku");
  assert.equal(modelBaseForAgent("codex", "gpt-5"), "gpt-5");
});

test("长上下文后缀补在全名之后，不再产生短别名", () => {
  assert.equal(with1MSuffix("sonnet", true), "sonnet[1m]");
  assert.equal(with1MSuffix("os", true), "sonnet[1m]");
  assert.equal(with1MSuffix("haiku[1m]", false), "haiku");
  assert.equal(with1MSuffix("gpt-5", true), "gpt-5[1m]");
});

test("发送前归一：旧会话里的短名也按全名上线", () => {
  assert.equal(canonicalModelForAgent("claude", "os"), "sonnet");
  assert.equal(canonicalModelForAgent("claude", "ok[1m]"), "haiku[1m]");
  assert.equal(canonicalModelForAgent("claude", "sonnet[1m]"), "sonnet[1m]");
  assert.equal(canonicalModelForAgent("claude", "deepseek-v4-pro"), "deepseek-v4-pro");
  assert.equal(canonicalModelForAgent("codex", "os"), "os");
});
