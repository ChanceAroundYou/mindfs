import { test } from "vitest";
import assert from "node:assert/strict";
import { rawReadFileSync } from "./source-map.mjs";

const read = (path) => rawReadFileSync(new URL(path, import.meta.url), "utf8");

// G-UZ：安卓端设置页顶进状态栏、九个分区横向滚动、Agent 安装列表永远为空、
// Agent 配置浮层被挤成窄条。这几条都是原生壳 + 窄屏才出现的行为，用源码契约钉住。
test("settings page keeps the Android safe area on the top and bottom edges", () => {
  const css = read("../src/components/settings/SettingsPage.css");
  assert.match(
    css,
    /padding:\s*calc\(16px \+ max\(var\(--mindfs-safe-area-top, 0px\), env\(safe-area-inset-top, 0px\)\)\) 18px 14px;/,
  );
  assert.match(
    css,
    /padding:\s*18px 18px calc\(28px \+ max\(var\(--mindfs-safe-area-bottom, 0px\), env\(safe-area-inset-bottom, 0px\)\)\);/,
  );
  // 安卓 WebView 的 env() 恒为 0，只剩 env() 的写法会把标题留在状态栏下面。
  assert.ok(!/padding: calc\(16px \+ env\(safe-area-inset-top, 0px\)\)/.test(css));
});

test("settings navigation is a three-column grid on phones", () => {
  const css = read("../src/components/settings/SettingsPage.css");
  const mobile = css.slice(css.indexOf("@media (max-width: 700px)"));
  assert.match(mobile, /\.settings-page__nav\s*\{[^}]*display:\s*grid;/);
  assert.match(mobile, /\.settings-page__nav\s*\{[^}]*grid-template-columns:\s*repeat\(3, minmax\(0, 1fr\)\);/);
  assert.ok(!/overflow-x:\s*auto;/.test(mobile.slice(0, mobile.indexOf(".settings-nav-item"))));
});

test("the settings page loads the agent catalog itself instead of waiting for the file tree flow", () => {
  const section = read("../src/components/settings/AgentSettingsSection.tsx");
  assert.match(section, /ctx\.loadAgentLifecycleAgents/);
  assert.match(section, /React\.useEffect\(/);
  assert.match(section, /embedded/);
  assert.match(section, /onRetry=/);

  const transitions = read("../src/components/file/useAgentConfigFlowTransitions.ts");
  assert.match(transitions, /const loadAgentLifecycleAgents = useCallback/);
  assert.match(transitions, /openAgentLifecycleFlow[\s\S]*loadAgentLifecycleAgents\(\)/);
  assert.match(transitions, /^\s{4}loadAgentLifecycleAgents,/m);
});

test("the embedded agent lifecycle list does not repeat the settings section title", () => {
  const popover = read("../src/components/file/AgentLifecyclePopover.tsx");
  assert.match(popover, /embedded = false/);
  assert.match(popover, /embedded \? null : \(/);
  assert.match(popover, /agentConfig\.lifecycleTitle/);
  // 嵌入时不再画自己的卡片边框，否则设置页里出现两层框。
  assert.match(popover, /border: embedded \? "none"/);
});

test("the agent config flow opens as a bounded centered card on phones", () => {
  const overlay = read("../src/components/file/FileTreeAgentConfigOverlay.tsx");
  assert.match(overlay, /import \{ createPortal \} from "react-dom";/);
  assert.match(overlay, /useNarrowViewport\(700\)/);
  assert.match(overlay, /createPortal\(/);
  assert.match(overlay, /alignItems: "center"/);
  assert.match(overlay, /maxWidth: "520px"/);
  assert.match(overlay, /var\(--mindfs-safe-area-top/);
  assert.ok(!/flexDirection: "column",\s*background: "var\(--background-color/.test(overlay));
});

test("single-button rows span the full width and label rows are vertically centered", () => {
  const popover = read("../src/components/file/AgentConfigPopover.tsx");
  assert.match(popover, /agentConfigActionRowStyle, gridTemplateColumns: "1fr"/);
  assert.match(popover, /agentConfigActionRowStyle, alignItems: "center"/);
  // 配置页不再多印一个「当前可切换配置」标题，下面只有分组标题。
  assert.ok(!/agentConfig\.currentConfig/.test(popover));
});

test("provider rows wrap instead of squeezing the model selector on narrow screens", () => {
  const actions = read("../src/components/file/AgentConfigProviderActions.tsx");
  assert.match(actions, /flexWrap: "wrap"/);
  const popover = read("../src/components/file/AgentConfigPopover.tsx");
  assert.match(popover, /flexWrap: "wrap"/);
  assert.match(popover, /style=\{\{ flex: "1 1 140px" \}\}/);
  const select = read("../src/components/agent/ProviderModelSelect.tsx");
  assert.match(select, /style\?: React\.CSSProperties;/);
  assert.match(select, /\.\.\.style \}/);
});

test("profile entries no longer repeat the group label under every row", () => {
  const list = read("../src/components/file/AgentConfigProfileList.tsx");
  assert.match(list, /agentConfig\.sharedProfiles/);
  assert.match(list, /agentConfig\.localSnapshots/);
  assert.ok(!/agentConfig\.sharedProfile" : "agentConfig\.localSnapshot"/.test(list));
});