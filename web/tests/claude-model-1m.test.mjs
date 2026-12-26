import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

test("claude-model-1m", async () => {
const root = path.resolve(import.meta.dirname, "..");
// model 帮助函数已拆到 action/modelUtils（2026-09 ActionBar 拆分），契约随文件走，内容不变。
const actionBar = fs.readFileSync(path.join(root, "src/components/action/ActionBar.tsx"), "utf8");
const useActionBar = fs.readFileSync(path.join(root, "src/components/action/useActionBar.ts"), "utf8");
const actionBarControls = fs.readFileSync(path.join(root, "src/components/action/ActionBarControls.tsx"), "utf8");
const modelUtils = fs.readFileSync(path.join(root, "src/components/action/modelUtils.ts"), "utf8");
// 2026-12-09：模型名归一与别名判断收口到 shared/modelName（app 层不能 import components）。
const modelName = fs.readFileSync(path.join(root, "src/shared/modelName.ts"), "utf8");
const selector = fs.readFileSync(path.join(root, "src/components/agent/AgentSelector.tsx"), "utf8");
const selectorParts = fs.readFileSync(path.join(root, "src/components/agent/agentSelectorUtils.ts"), "utf8");
const useAgentSelector = fs.readFileSync(path.join(root, "src/components/agent/useAgentSelector.ts"), "utf8");
const streamCache = fs.readFileSync(path.join(root, "src/app/useSessionStreamCache.ts"), "utf8");

assert.match(modelName, /function modelBaseForAgent\(agentName: string \| undefined, model: string\)/, "modelBaseForAgent must compare Claude aliases on their canonical base");
assert.match(useActionBar, /modelBaseForAgent\(selectedAgent\.name, item\.id\) === modelBaseForAgent\(selectedAgent\.name, model\)/, "ActionBar must retain of[1m] when the advertised model is fable");
assert.match(modelName, /function claudeModelBase\(model: string\)/, "AgentSelectorParts must compare Claude aliases on their canonical base");
// 2026-09-24：这条断言原先要求「选中具体模型就丢掉 1M」，把 bug 当成了契约。
// 根因是下拉回传的 models[].id 不带 [1m] 后缀，于是 has1MSuffix(explicitModel) 恒为 false，
// 切一次模型就静默清掉 1M（勾选框还亮着、实际请求已退回普通上下文并触发压缩）。
// 现在改为：1M/effort 由 resolveLongContextOnSwitch / resolveEffortOnSwitch 决定，
// 行为级断言见 long-context-inheritance.test.mjs（那里真跑函数，不认写法）。
assert.match(actionBarControls, /resolveLongContextOnSwitch\(\{/, "ActionBar must inherit the 1M toggle via resolveLongContextOnSwitch");
assert.match(actionBarControls, /resolveEffortOnSwitch\(\{/, "ActionBar must inherit the thinking effort via resolveEffortOnSwitch");
assert.doesNotMatch(useActionBar, /setLongContext\(isClaudeAgentName\(nextAgent\) && has1MSuffix\(explicitModel\)\)/, "must not derive the 1M toggle from the bare model id (it has no [1m] suffix)");

console.log("claude-model-1m.test.mjs: OK");

// Third-party / generic models must NOT be rewritten to op/os alias, but MUST support generic [1m].
assert.match(modelName, /function isClaudeAliasModelName\(model: string\)/, "modelUtils must guard alias family");
assert.match(modelName, /if \(isClaudeAliasModelName\(base\)\) \{/, "with1MSuffix must be generic (alias branch + generic branch)");
assert.match(modelName, /return enabled \? `\$\{base\}\[1m\]` : base;/, "with1MSuffix must append [1m] for generic models");
assert.match(modelName, /function isClaudeAliasModelName\(model: string\)/, "AgentSelectorParts must guard alias family");
assert.match(modelName, /if \(!isClaudeAliasModelName\(model\)\) return strip1MSuffix\(model\);/, "AgentSelectorParts claudeModelBase must passthrough non-alias models");
assert.match(useAgentSelector, /if \(isClaudeAliasModelName\(targetModel\)\)/, "AgentSelector submenu fallback must only alias-match inside family");
assert.match(useAgentSelector, /strip1MSuffix\(item\.id\) === strip1MSuffix\(targetModel\)/, "AgentSelector must handle generic [1m] fallback");

// Realtime optimistic display must carry model_display_name from backend (user_message push + accepted ack + chunk merge).
// 2026-09 App.tsx 拆分：WS 事件处理器整块搬到 app/useRealtimeEvents.ts，契约随文件走。
const realtime = fs.readFileSync(path.join(root, "src/app/useRealtimeEvents.ts"), "utf8");
assert.match(realtime, /model_display_name:\s*exchange\?\.model_display_name/, "App must store model_display_name from session.user_message WS push");
// 2026-09 App.tsx 拆分：运行时元信息解析与 chunk 合并搬到 app/useSessionStreamCache.ts，契约随文件走。
assert.match(streamCache, /model_display_name: pickText\("model_display_name"\)/, "App runtime meta must resolve model_display_name like model");
assert.match(streamCache, /model: runtimeMeta\.model \|\| last\.model,\s*model_display_name: runtimeMeta\.model_display_name,/, "chunk merge uses the resolved model display name");
assert.doesNotMatch(streamCache, /runtimeMeta\.model_display_name \|\| last\.model_display_name/, "a changed model must not inherit the previous display name");
assert.match(realtime, /payload\?\.model_display_name/, "App session.accepted must backfill realtime model_display_name");

console.log("claude-model-1m-realtime-display.test.mjs: OK");
});
