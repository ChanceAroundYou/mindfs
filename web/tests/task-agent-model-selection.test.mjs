import assert from "node:assert/strict";
import { test } from "vitest";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import {
  taskSelectedModel,
  switchTaskAgent,
  toggleTaskLongContext,
} from "../src/components/task/taskTurnSelection.ts";

// AgentSelector 的回调是 (agent, model?)，外加 mode / effort / longContext /
// fastService 四个档位回调。两处任务入口（新建面板、任务详情输入框）都必须把
// 这些选择存下来并发给后端；只存 agent 会让「切换模型/档位」看起来没有任何效果。
const root = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

test("task detail composer forwards agent, model and execution tiers", () => {
  const input = read("src/components/task/TaskMessageInput.tsx");
  assert.match(input, /onAgentChange\?: \(agent: string, model\?: string\) => void;/);
  assert.match(input, /model=\{model\}/, "the selector must render the stored model");
  for (const prop of ["effort", "longContext", "fastService", "mode"]) {
    assert.match(input, new RegExp(`${prop}=\\{${prop}\\}`), `TaskMessageInput must render ${prop}`);
  }
  assert.match(
    input,
    /onAgentChange=\{onAgentChange\}/,
    "TaskMessageInput must not drop the selector's second argument",
  );
  assert.match(input, /onEffortChange=\{onEffortChange\}/);
  assert.match(input, /onLongContextChange=\{onLongContextChange\}/);
  assert.match(input, /onFastServiceChange=\{onFastServiceChange\}/);
  assert.match(input, /onModeChange=\{onModeChange\}/);

  const view = read("src/components/task/ConversationView.tsx");
  assert.match(view, /const \[turn, setTurn\] = useState<TaskTurnChoice>/);
  assert.match(view, /onAgentChange=\{handleAgentSwitch\}/);
  assert.match(
    view,
    /setTurn\(\(prev\) => switchTaskAgent\(prev, nextAgent, nextModel, agents\)\)/,
    "ConversationView must persist the whole agent/model/tier selection",
  );
  assert.match(
    view,
    /await sender\.send\(\s*taskId,\s*rootId,\s*\{[\s\S]{0,600}?attachments: pendingAttachments,/,
    "the next task message must carry the whole selection",
  );
  assert.match(
    view,
    /\.\.\.\(turn\.model \? \{ model: with1MSuffix\(turn\.model, !!turn\.longContext\) \} : \{\}\)/,
    "the 1m suffix is resolved when the message is posted",
  );
  const helper = read("src/components/task/taskTurnSelection.ts");
  assert.match(helper, /export function switchTaskAgent<T extends TaskTurnChoice>/);
  assert.match(helper, /model: nextLongContext \? with1MSuffix\(modelBase, true\) : strip1MSuffix\(modelBase\)/);
  assert.match(helper, /export function toggleTaskLongContext<T extends TaskTurnChoice>/);
});

test("task message request carries model and execution tiers", () => {
  const hook = read("src/hooks/useTaskMessageSend.ts");
  assert.match(hook, /model\?: string;/);
  assert.match(hook, /effort\?: string;/);
  assert.match(hook, /fastService\?: "" \| "on" \| "off";/);
  assert.match(hook, /mode\?: string;/);
  assert.match(hook, /\.\.\.\(input\.model \? \{ model: input\.model \} : \{\}\),/);
  assert.match(hook, /\.\.\.\(input\.effort \? \{ effort: input\.effort \} : \{\}\),/);
  assert.match(hook, /\.\.\.\(input\.fastService \? \{ fastService: input\.fastService \} : \{\}\),/);
  assert.match(hook, /\.\.\.\(input\.mode \? \{ agentMode: input\.mode \} : \{\}\),/);

  const messages = read("src/services/task/taskMessages.ts");
  assert.match(messages, /model\?: string;/);
  assert.match(messages, /effort\?: string;/);
  assert.match(messages, /fastService\?: "" \| "on" \| "off";/);
  assert.match(messages, /agentMode\?: string;/);
  assert.match(messages, /if \(input\.model\) body\.model = input\.model;/);
  assert.match(messages, /if \(input\.effort\) body\.effort = input\.effort;/);
  assert.match(messages, /if \(input\.fastService\) body\.fast_service = input\.fastService;/);
  assert.match(messages, /if \(input\.agentMode\) body\.agent_mode = input\.agentMode;/);
});

test("create panel and createTask carry model and execution tiers", () => {
  const panel = read("src/components/app/TaskInlineEditPanel.tsx");
  assert.match(panel, /model=\{taskSelectedModel\(taskInlineEdit\)\}/);
  assert.match(panel, /effort=\{taskInlineEdit\.effort\}/);
  assert.match(panel, /longContext=\{taskInlineEdit\.longContext\}/);
  assert.match(panel, /fastService=\{taskInlineEdit\.fastService\}/);
  assert.match(panel, /mode=\{taskInlineEdit\.mode\}/);
  assert.match(
    panel,
    /onAgentChange=\{\(next, nextModel\) => setTaskInlineEdit\(\(prev\) => prev \? switchTaskAgent\(prev, next, nextModel, agents\) : prev\)\}/,
    "the create panel must store the whole selection",
  );
  assert.match(panel, /onEffortChange=/);
  assert.match(panel, /onLongContextChange=/);
  assert.match(panel, /onFastServiceChange=/);
  assert.match(panel, /onModeChange=/);

  const appTask = read("src/app/appTask.ts");
  assert.match(appTask, /model\?: string;/);
  assert.match(appTask, /effort\?: string;/);
  assert.match(appTask, /longContext\?: boolean;/);
  assert.match(appTask, /fastService\?: "" \| "on" \| "off";/);
  assert.match(appTask, /mode\?: string;/);
  const composer = read("src/app/useTaskComposer.ts");
  assert.match(composer, /model: "",/);
  assert.match(composer, /model: with1MSuffix\(edit\.model \|\| "", !!edit\.longContext\)/);
  assert.match(composer, /effort: edit\.effort,/);
  assert.match(composer, /fastService: edit\.fastService,/);
  assert.match(composer, /mode: edit\.mode,/);
  const crud = read("src/services/task/crud.ts");
  assert.match(crud, /model\?: string;/);
  assert.match(crud, /effort\?: string;/);
  assert.match(crud, /fastService\?: "" \| "on" \| "off";/);
  assert.match(crud, /mode\?: string;/);
  assert.match(crud, /\.\.\.\(options\?\.model \? \{ model: options\.model \} : \{\}\),/);
  assert.match(crud, /\.\.\.\(options\?\.effort \? \{ effort: options\.effort \} : \{\}\),/);
  assert.match(crud, /\.\.\.\(options\?\.fastService \? \{ fast_service: options\.fastService \} : \{\}\),/);
  assert.match(crud, /\.\.\.\(options\?\.mode \? \{ agent_mode: options\.mode \} : \{\}\),/);
});
test("任务中点选默认模型撤销本轮覆盖，直接切换 Agent 仍采用其偏好", () => {
  const agents = [{ name: "codex", default_model_id: "astra", models: [
    { id: "astra", efforts: ["persistent"] },
  ] }];
  const prev = { agent: "codex", model: "other", effort: "persistent", fastService: "off" };
  const reset = switchTaskAgent(prev, "codex", "", agents);
  assert.equal(reset.model, "");
  assert.equal(reset.effort, "persistent");
  assert.equal(reset.fastService, "off");
  assert.equal(switchTaskAgent({ agent: "claude" }, "codex", undefined, agents).model, "astra");
});

test("turn selection preserves 1m across model switches and toggles it explicitly", () => {
  const agents = [
    {
      name: "claude",
      default_model_id: "sonnet",
      default_effort: "medium",
      models: [
        { id: "sonnet", efforts: ["low", "medium", "high"], supportEffort: true },
        { id: "haiku", efforts: ["low", "medium"], supportEffort: true },
      ],
    },
    { name: "codex", default_model_id: "gpt-5", models: [] },
  ];
  const prev = { agent: "claude", model: "sonnet[1m]", longContext: true, effort: "high" };
  const reset = switchTaskAgent({ ...prev, model: "haiku[1m]" }, "claude", "", agents);
  assert.equal(reset.model, "sonnet[1m]");
  assert.equal(taskSelectedModel(reset), "");
  assert.equal(toggleTaskLongContext(reset, false, agents).model, "");
  const pinned = switchTaskAgent(reset, "claude", "sonnet", agents);
  assert.equal(taskSelectedModel(pinned), "sonnet[1m]");
  const switched = switchTaskAgent(prev, "claude", "haiku", agents);
  assert.equal(switched.model, "haiku[1m]", "switching model under claude keeps 1m");
  assert.equal(switched.longContext, true);
  const crossAgent = switchTaskAgent(prev, "codex", undefined, agents);
  assert.equal(crossAgent.longContext, false, "non-claude agent drops 1m");
  assert.doesNotMatch(crossAgent.model, /\[1m\]$/);
  assert.equal(
    toggleTaskLongContext({ agent: "claude", model: "sonnet" }, true, agents).model,
    "sonnet[1m]",
  );
  assert.equal(
    toggleTaskLongContext({ agent: "claude", model: "sonnet[1m]" }, false, agents).model,
    "sonnet",
  );
});
