import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

test("Agent 菜单按内容自适应高度，分区收起后重新定位", () => {
  const hook = read("../src/components/agent/useAgentSelector.ts");
  const header = read("../src/components/agent/AgentSelectorMenuHeader.tsx");
  const selector = read("../src/components/agent/AgentSelector.tsx");

  // 左列不再用一次性量出的固定高度钉死，只保留 maxHeight + overflowY。
  assert.doesNotMatch(hook, /menuBodyHeight/);
  assert.doesNotMatch(header, /menuBodyHeight/);
  assert.doesNotMatch(selector, /menuBodyHeight/);

  // 定位 effect 依赖分区展开标志，收起/展开后重算菜单位置。
  assert.match(
    hook,
    /modelSectionExpanded,\s*modeSectionExpanded,\s*effortSectionExpanded,\s*serviceTierSectionExpanded,\s*\]/,
  );
});

test("异步内容改变菜单尺寸时重新定位，错误态重试后不悬空", () => {
  const hook = read("../src/components/agent/useAgentSelector.ts");
  assert.match(hook, /useAnchoredMenuPosition\(\{\s*open: isOpen && viewportMenu/);
  const position = read("../src/hooks/useAnchoredMenuPosition.ts");
  assert.match(position, /new ResizeObserver\(/);
  assert.match(position, /observer\.observe\(menu\)/);
  assert.match(position, /setTick\(\(value\) => value \+ 1\)/);
});

test("模型分区不再提供搜索框，模型列表直接按顺序渲染", () => {
  const hook = read("../src/components/agent/useAgentSelector.ts");
  const selector = read("../src/components/agent/AgentSelector.tsx");
  const parts = read("../src/components/agent/AgentSelectorParts.tsx");
  assert.doesNotMatch(hook, /modelSearch|filteredSubmenuModels/);
  assert.doesNotMatch(selector, /modelSearch|filteredSubmenuModels|modelNoMatch/);
  assert.doesNotMatch(parts, /AGENT_MODEL_SEARCH_THRESHOLD/);
});

test("默认模型只保留一行选项，不再单列生效值与来源", () => {
  const selector = read("../src/components/agent/AgentSelector.tsx");
  const utils = read("../src/components/agent/agentSelectorUtils.ts");
  assert.doesNotMatch(selector, /defaultModelHint/);
  assert.doesNotMatch(utils, /agentDefaultModelHint|agentDefaultModelLabel/);
  assert.match(selector, /agent\.defaultModelDescription/);
});