import assert from "node:assert/strict";
import { test } from "vitest";
import fs from "./source-map-fs.mjs";
import path from "node:path";

test("task agent override wiring", () => {
  // 任务留言输入栏支持显式选择 Agent：复用 AgentSelector，把选择随留言传到后端；
  // 不选则不带 agent 字段（后端沿用主会话/默认行为）。

  const root = path.resolve(import.meta.dirname, "..");
  const input = fs.readFileSync(path.join(root, "src/components/task/TaskMessageInput.tsx"), "utf8");
  const conv = fs.readFileSync(path.join(root, "src/components/task/ConversationView.tsx"), "utf8");
  const hook = fs.readFileSync(path.join(root, "src/hooks/useTaskMessageSend.ts"), "utf8");
  const service = fs.readFileSync(path.join(root, "src/services/task/taskMessages.ts"), "utf8");
  const panel = fs.readFileSync(path.join(root, "src/components/task/TaskDetailPanel.tsx"), "utf8");
  const gate = fs.readFileSync(path.join(root, "src/components/app/TaskDetailPanelGate.tsx"), "utf8");
  const app = fs.readFileSync(path.join(root, "src/app/AppRootView.tsx"), "utf8");

  assert.match(input, /AgentSelector/, "TaskMessageInput must reuse the existing AgentSelector");
  assert.match(
    input,
    /onAgentChange=\{\(next, nextModel\) => onAgentChange\(next, nextModel\)\}/,
    "agent/model selection is lifted out of TaskMessageInput",
  );
  assert.match(
    input,
    /extraControlsExtraInset=\{agents && agents\.length > 0 \? 34 : 0\}/,
    "the agent selector joins the inline right-side control group, so single-line text reserves extra width",
  );

  assert.match(conv, /const \[turn, setTurn\] = useState<TaskTurnChoice>/, "conversation owns the whole turn selection");
  assert.match(
    conv,
    /await sender\.send\(\s*taskId,\s*rootId,\s*\{/,
    "send posts through the message sender with task + root identity",
  );
  assert.match(
    conv,
    /\.\.\.\(turn\.agent \? \{ agent: turn\.agent \} : \{\}\)/,
    "send forwards agent only when set",
  );
  assert.match(
    conv,
    /\.\.\.\(turn\.model \? \{ model: with1MSuffix\(turn\.model, !!turn\.longContext\) \} : \{\}\)/,
    "send forwards model with the 1m suffix resolved at the call site",
  );
  assert.match(conv, /agent=\{turn\.agent \|\| ""\}/, "input receives controlled agent value");
  assert.match(conv, /model=\{turn\.model \|\| ""\}/, "input receives controlled model value");
  assert.match(conv, /effort=\{turn\.effort \|\| ""\}/, "input receives controlled effort value");
  assert.match(conv, /longContext=\{!!turn\.longContext\}/, "input receives controlled 1m value");

  assert.match(hook, /agent\?: string/, "useTaskMessageSend input accepts agent");
  assert.match(hook, /model\?: string/, "useTaskMessageSend input accepts model");
  assert.match(hook, /\.\.\.\(input\.agent \? \{ agent: input\.agent \} : \{\}\)/, "hook forwards agent only when set");
  assert.match(hook, /\.\.\.\(input\.model \? \{ model: input\.model \} : \{\}\)/, "hook forwards model only when set");

  assert.match(service, /agent\?: string/, "createTaskMessage input accepts agent");
  assert.match(service, /model\?: string/, "createTaskMessage input accepts model");
  assert.match(service, /if \(input\.agent\) body\.agent = input\.agent;/, "service omits agent when empty (keep default behavior)");
  assert.match(service, /if \(input\.model\) body\.model = input\.model;/, "service omits model when empty (keep default behavior)");
  assert.doesNotMatch(service, /appURL\(`\/api\/tasks\/[^`]*\/activities/, "message writes never touch the retired /activities endpoints");

  assert.match(panel, /agents\?: AgentStatus\[\]/, "TaskDetailPanel accepts agents");
  assert.match(panel, /agents=\{agents\}/, "TaskDetailPanel passes agents to ConversationView");
  assert.match(gate, /agents=\{agents\}/, "gate forwards agents");
  assert.match(app, /agents=\{availableAgents\}/, "AppRootView wires availableAgents into task panel");
});