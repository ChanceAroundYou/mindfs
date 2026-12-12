import assert from "node:assert/strict";
import { test } from "vitest";
import fs from "./source-map-fs.mjs";
import path from "node:path";

// AgentSelector 的回调是 (agent, model?)：两处任务入口（新建面板、任务详情输入框）
// 都必须把第二个参数一起存下来并发给后端。只存 agent 会让「切换模型」看起来没有
// 任何效果——之前正是这样丢掉了 model。
const root = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

test("task detail composer forwards agent and model", () => {
  const input = read("src/components/task/ActivityInput.tsx");
  assert.match(input, /onAgentChange\?: \(agent: string, model\?: string\) => void;/);
  assert.match(input, /model=\{model\}/, "the selector must render the stored model");
  assert.match(
    input,
    /onAgentChange=\{\(next, nextModel\) => onAgentChange\(next, nextModel\)\}/,
    "ActivityInput must not drop the selector's second argument",
  );

  const view = read("src/components/task/ConversationView.tsx");
  assert.match(view, /const \[modelChoice, setModelChoice\] = useState\(""\);/);
  assert.match(
    view,
    /onAgentChange=\{\(next, nextModel\) => \{[\s\S]{0,160}?setModelChoice\(nextModel \?\? ""\)/,
    "ConversationView must persist the model half of the selection",
  );
  assert.match(
    view,
    /send\(text, choice, versionId, pendingAttachments, agentChoice, modelChoice\)/,
    "the next task turn must carry the selected model",
  );
});

test("task activity request carries model", () => {
  const hook = read("src/hooks/useTaskActivities.ts");
  assert.match(hook, /model\?: string,/);
  assert.match(hook, /\.\.\.\(model \? \{ model \} : \{\}\),/);

  const activities = read("src/services/activities.ts");
  assert.match(activities, /model\?: string;/);
  assert.match(activities, /if \(model\) body\.model = model;/);
});

test("create panel and createTask carry model", () => {
  const panel = read("src/components/app/TaskInlineEditPanel.tsx");
  assert.match(panel, /model=\{taskInlineEdit\.model\}/);
  assert.match(
    panel,
    /onAgentChange=\{\(next, nextModel\) => setTaskInlineEdit\([\s\S]{0,200}?agent: next, model: nextModel \?\? ""/,
    "the create panel must store the model together with the agent",
  );

  const appTask = read("src/app/appTask.ts");
  assert.match(appTask, /model\?: string;/);
  const composer = read("src/app/useTaskComposer.ts");
  assert.match(composer, /model: "",/);
  assert.match(composer, /model: edit\.model,/);
  const crud = read("src/services/task/crud.ts");
  assert.match(crud, /model\?: string;/);
  assert.match(crud, /\.\.\.\(options\?\.model \? \{ model: options\.model \} : \{\}\),/);
});