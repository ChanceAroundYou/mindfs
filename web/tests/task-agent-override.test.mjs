import assert from "node:assert/strict";
import { test } from "vitest";
import fs from "./source-map-fs.mjs";
import path from "node:path";

test("task agent override wiring", () => {
  // 任务留言输入栏支持显式选择 Agent：复用 AgentSelector，把选择随留言传到后端；
  // 不选则不带 agent 字段（后端沿用主会话/默认行为）。

  const root = path.resolve(import.meta.dirname, "..");
  const input = fs.readFileSync(path.join(root, "src/components/task/ActivityInput.tsx"), "utf8");
  const conv = fs.readFileSync(path.join(root, "src/components/task/ConversationView.tsx"), "utf8");
  const hook = fs.readFileSync(path.join(root, "src/hooks/useTaskActivities.ts"), "utf8");
  const service = fs.readFileSync(path.join(root, "src/services/activities.ts"), "utf8");
  const panel = fs.readFileSync(path.join(root, "src/components/task/TaskDetailPanel.tsx"), "utf8");
  const gate = fs.readFileSync(path.join(root, "src/components/app/TaskDetailPanelGate.tsx"), "utf8");
  const app = fs.readFileSync(path.join(root, "src/app/AppRootView.tsx"), "utf8");

  assert.match(input, /AgentSelector/, "ActivityInput must reuse the existing AgentSelector");
  assert.match(
    input,
    /onAgentChange=\{\(next, nextModel\) => onAgentChange\(next, nextModel\)\}/,
    "agent/model selection is lifted out of ActivityInput",
  );
  assert.match(
    input,
    /extraControlsExtraInset=\{agents && agents\.length > 0 \? 34 : 0\}/,
    "the agent selector joins the inline right-side control group, so single-line text reserves extra width",
  );

  assert.match(conv, /const \[turn, setTurn\] = useState<TaskTurnChoice>/, "conversation owns the whole turn selection");
  assert.match(conv, /send\(text, choice, versionId, pendingAttachments, turn\.agent, effectiveModel, turn\.effort, turn\.fastService, turn\.mode\)/, "send passes agent, model and tiers");
  assert.match(conv, /agent=\{turn\.agent \|\| ""\}/, "input receives controlled agent value");
  assert.match(conv, /model=\{turn\.model \|\| ""\}/, "input receives controlled model value");
  assert.match(conv, /effort=\{turn\.effort \|\| ""\}/, "input receives controlled effort value");
  assert.match(conv, /longContext=\{!!turn\.longContext\}/, "input receives controlled 1m value");

  assert.match(hook, /agent\?: string/, "useTaskActivities send signature accepts agent");
  assert.match(hook, /model\?: string/, "useTaskActivities send signature accepts model");
  assert.match(hook, /\.\.\.\(agent \? \{ agent \} : \{\}\)/, "hook forwards agent only when set");
  assert.match(hook, /\.\.\.\(model \? \{ model \} : \{\}\)/, "hook forwards model only when set");

  assert.match(service, /agent\?: string/, "createActivity service accepts agent");
  assert.match(service, /const agent = String\(req\.agent \|\| ""\)\.trim\(\);/, "service trims agent");
  assert.match(service, /if \(agent\) body\.agent = agent;/, "service omits agent when empty (keep default behavior)");
  assert.match(service, /const model = String\(req\.model \|\| ""\)\.trim\(\);/, "service trims model");
  assert.match(service, /if \(model\) body\.model = model;/, "service omits model when empty (keep default behavior)");

  assert.match(panel, /agents\?: AgentStatus\[\]/, "TaskDetailPanel accepts agents");
  assert.match(panel, /agents=\{agents\}/, "TaskDetailPanel passes agents to ConversationView");
  assert.match(gate, /agents=\{agents\}/, "gate forwards agents");
  assert.match(app, /agents=\{availableAgents\}/, "AppRootView wires availableAgents into task panel");
});
