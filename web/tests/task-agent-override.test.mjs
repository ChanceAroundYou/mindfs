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
  assert.match(input, /onAgentChange=\{\(next\) => onAgentChange\(next\)\}/, "agent selection is lifted out of ActivityInput");
  assert.match(
    input,
    /extraControlsExtraInset=\{agents && agents\.length > 0 \? 34 : 0\}/,
    "the agent selector joins the inline right-side control group, so single-line text reserves extra width",
  );

  assert.match(conv, /const \[agentChoice, setAgentChoice\] = useState\(""\);/, "conversation owns agent choice state");
  assert.match(conv, /send\(text, choice, versionId, pendingAttachments, agentChoice\)/, "send passes agent choice");
  assert.match(conv, /agent=\{agentChoice\}/, "input receives controlled agent value");

  assert.match(hook, /agent\?: string/, "useTaskActivities send signature accepts agent");
  assert.match(hook, /\.\.\.\(agent \? \{ agent \} : \{\}\)/, "hook forwards agent only when set");

  assert.match(service, /agent\?: string/, "createActivity service accepts agent");
  assert.match(service, /const agent = String\(req\.agent \|\| ""\)\.trim\(\);/, "service trims agent");
  assert.match(service, /if \(agent\) body\.agent = agent;/, "service omits agent when empty (keep default behavior)");

  assert.match(panel, /agents\?: AgentStatus\[\]/, "TaskDetailPanel accepts agents");
  assert.match(panel, /agents=\{agents\}/, "TaskDetailPanel passes agents to ConversationView");
  assert.match(gate, /agents=\{agents\}/, "gate forwards agents");
  assert.match(app, /agents=\{availableAgents\}/, "AppRootView wires availableAgents into task panel");
});
