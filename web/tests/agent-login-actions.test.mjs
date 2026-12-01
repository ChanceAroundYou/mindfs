import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

test("agent error panel exposes Codex login and the Antigravity terminal command", () => {
  const banner = read("../src/components/agent/AgentSelectorErrorBanner.tsx");
  const selector = read("../src/components/agent/AgentSelector.tsx");
  const selectorHook = read("../src/components/agent/useAgentSelector.ts");
  const controls = read("../src/components/action/ActionBarControls.tsx");
  const actionBar = read("../src/components/action/ActionBar.tsx");
  const slashHandlers = read("../src/app/realtimeWsSlashCommandHandlers.ts");
  const slashSender = read("../src/app/useSendMessageSlashCommand.ts");
  const en = read("../src/i18n/locales/en-US-agents.ts");
  const zh = read("../src/i18n/locales/zh-CN-agents.ts");

  assert.match(banner, /const ANTIGRAVITY_LOGIN_COMMAND = "agy acp --login"/);
  assert.match(banner, /agentName === "codex" && Boolean\(onAgentLogin\)/);
  assert.match(banner, /onAgentLogin\?\.\("codex"\)/);
  assert.match(banner, /onAgentLogin\?\.\("antigravity"\)/);
  assert.match(banner, /agentName === "antigravity"/);
  assert.match(banner, /copyText\(ANTIGRAVITY_LOGIN_COMMAND\)/);
  assert.match(selector, /onAgentLogin=\{handleAgentLogin\}/);
  assert.match(selectorHook, /const handleAgentLogin = useCallback\(/);
  assert.match(selectorHook, /setIsOpen\(false\);\s*setSubmenuAgent\(null\);\s*setErrorAgent\(null\);/);
  assert.match(controls, /onAgentLogin=\{onAgentLogin\}/);
  assert.match(
    actionBar,
    /await onSendMessage\(\s*"\/login",\s*"chat",\s*targetAgent,/,
    "the button must reuse the existing slash command path for the selected agent",
  );
  assert.match(slashSender, /codex: \["status", "login"\]/);
  assert.match(slashSender, /antigravity: \["login"\]/);
  assert.match(slashSender, /if \(!allowsTransientSlashCommand\(effectiveAgent, transientSlashCommand\)\) \{/);
  assert.doesNotMatch(slashSender, /if \(effectiveAgent !== "codex"\) \{/);

  // URL / code / status continue to render through the existing login_notice event.
  assert.match(slashHandlers, /event\.type === "login_notice"/);
  assert.match(slashHandlers, /verificationUrl:/);
  assert.match(slashHandlers, /userCode:/);
  assert.match(slashHandlers, /status: noticeStatus/);

  for (const [locale, source] of [["en", en], ["zh", zh]]) {
    for (const key of [
      "agent.codexLogin",
      "agent.codexLoginHint",
      "agent.antigravityLoginHint",
      "agent.antigravityLogin",
      "agent.antigravityLoginFallback",
      "agent.copyLoginCommand",
      "agent.loginCommandCopied",
    ]) {
      assert.ok(source.includes(`"${key}"`), `${locale} is missing ${key}`);
    }
  }
});
