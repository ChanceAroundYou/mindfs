import { afterEach, expect, test, vi } from "vitest";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { ContextSavingIndicator } from "../src/components/agent/ContextSavingIndicator";
import { zhCNProjects } from "../src/i18n/locales/zh-CN-projects";
import { zhCNAgents } from "../src/i18n/locales/zh-CN-agents";

const state = vi.hoisted(() => ({}));
vi.mock("../src/components/agent/useContextSaving", () => ({ useContextSaving: () => state }));
vi.mock("react-dom", () => ({ createPortal: (child) => child }));
vi.mock("../src/i18n/index", () => ({
  useI18n: () => ({
    t: (key, args) => (zhCNAgents[key] ?? zhCNProjects[key] ?? key).replace(/\{(\w+)\}/g, (_, name) => String(args[name])),
  }),
}));
afterEach(() => vi.unstubAllGlobals());

function render(hygiene = {}, latest = {}, summary = {}) {
  vi.stubGlobal("document", { body: {} });
  state.open = true;
  state.visible = true;
  state.hygiene = {
    enabled: true, state: "hint", context_tokens: 240000, context_window: 258400,
    context_window_reported: true, context_limit: 180880, active_seconds: 4560, ...hygiene,
  };
  state.saving = {
    requests: 2, saved_token_samples: 2, total_saved_tokens: 60000,
    context_token_samples: 2, total_folded_tokens: 98000, total_context_tokens: 345000,
    latest: {
      req_tokens_est: 575000, forward_tokens_est: 524100, tokens_est: 73200,
      blocks: 68, new_blocks: 0, usage_source: "response", usage_input: 1877,
      usage_cache_creation: 0, usage_cache_read: 238000, rewrite_tokens: 1877,
      saved_bytes: 90000, window_tokens: 258400, window_emergency_tokens: 230000, ...latest,
    }, ...summary,
  };
  state.savedBytes = state.saving.latest.saved_bytes;
  return renderToStaticMarkup(createElement(ContextSavingIndicator, { sessionKey: "test" }));
}

test("Codex 240k / 258.4k keeps the reminder, pressure and wire estimates distinct", () => {
  const html = render();
  expect(html).toContain("240k / 258.4k");
  expect(html).toContain("93%");
  expect(html).toContain("18.4k");
  expect(html).toContain("230k");
  expect(html).not.toMatch(/181k|235k|263k|本地预检线|23%/);
  expect(html).toContain("99%（238k tokens）");
  expect(html).toContain("50.9k tokens（8.9%）");
  expect(html).toContain("请求缩减 50.9k");
  expect(html).toContain("73.2k tokens");
  expect(html).toContain("60k tokens");
  expect(html).not.toContain("98k tokens");
  expect(html).toMatch(/<details>.*575k → 524k tokens.*<\/details>/);
  expect(html).toContain("立即压缩");
});

test("missing or old capacity and a different ledger window cannot invent remaining space", () => {
  for (const reported of [false, undefined]) {
    const html = render({ context_window: 200000, context_window_reported: reported });
    expect(html).not.toMatch(/200k|剩余窗口|230k|181k/);
    expect(html).toContain("240k");
  }
  const html = render({ context_window: 475000 });
  expect(html).toContain("240k / 475k");
  expect(html).not.toContain("230k");
  expect(html).toContain("235k");
});

test("real 200k and overflow never give a negative remaining count; empty ledger has no fake savings", () => {
  const html = render({ context_window: 200000 }, { saved_bytes: 0 }, { requests: 0 });
  expect(html).toContain("240k / 200k");
  expect(html).toMatch(/剩余窗口.*>0 tokens</);
  expect(html).not.toMatch(/-40k|请求缩减|230k/);
  expect(html.split("<details>")[0]).not.toContain("240k / 200k");
});

test("legacy rows use measured bytes when either body estimate is missing", () => {
  const html = render({}, { req_tokens_est: 0, req_bytes: 8192, folded_bytes: 6144, saved_bytes: 2048 });
  expect(html).toContain("请求缩减 2 KB");
  expect(html).toContain("2 KB（25%）");
  expect(html).not.toContain("73.2k tokens（");
});

test("status bar rounds counts while dialog retains exact Codex window", async () => {
  const { formatContextWindowLabel } = await import("../src/components/session/SessionViewerTokenViews");
  const usage = { totalTokens: 240000, modelContextWindow: 258400 };
  expect(formatContextWindowLabel(usage)).toBe("93%(240/258K)");
  expect(formatContextWindowLabel(usage, false)).toBe("240/258K");
  expect(render()).toContain("240k / 258.4k（93%）");
});

test("mixed ledger totals cover every request without extrapolating from partial samples", () => {
  const html = render({}, {}, { saved_token_samples: 1, total_saved_bytes: 204800 });
  expect(html).toContain("200 KB");
  expect(html).not.toContain("60k tokens");
});

test("Live Compact keeps the screenshot's reuse, timing and batch counts outside collapsed diagnostics", () => {
  const html = render({}, { req_tokens_est: 2114445, forward_tokens_est: 1873061, blocks: 117, fold_ms: 421 }, {
    recent_folds: { requests: 200, new_batches: 9, reused_only: 191, latest_kind: "reused" },
  });
  const main = html.split("<details>")[0];
  expect(main).toContain("Live Compact");
  expect(main).toContain("仅复用");
  expect(main).toContain("117");
  expect(main).toContain("241k tokens");
  expect(main).toContain("421 ms");
  expect(main).toContain("最近 200 次");
  expect(main).toContain("新增 9 批");
  expect(main).toContain("仅复用 191 次");
  expect(main).not.toMatch(/11%|240k|重算|剩余窗口|累计净缩减/);
  expect(html.match(/<details>/g)).toHaveLength(1);
  expect(html.split("</details>")[1]).toContain("立即压缩");
});

test("a legacy zero is unknown and a pressure warning without a fold still permits manual compact", () => {
  const legacy = render().split("<details>")[0];
  expect(legacy).not.toContain("仅复用");
  expect(legacy).toContain("68");
  const empty = render({}, { saved_bytes: 0 }, { requests: 0, total_saved_tokens: 0 });
  expect(empty).toContain("立即压缩");
  expect(empty).not.toContain("仅复用");
});

test("first-forward-only results stay distinct from historical reuse and archive failures", () => {
  const view = (first_forward) => render({}, { blocks: 0, first_forward }, {
    recent_folds: { requests: 0, new_batches: 0, reused_only: 0, latest_kind: "unknown" },
  }).split("<details>")[0];
  const first = view({ blocks: 3, new_blocks: 2, reused_blocks: 1 });
  expect(first).toContain("首次转发精简");
  expect(first).toContain("新增 2 · 复用 1");
  expect(first).not.toMatch(/仅复用|无法区分|最近 0 次/);
  const failed = view({ blocks: 0, archive_failures: 1 });
  expect(failed).toContain("归档失败，保留原文");
  expect(failed).not.toContain("仅复用");
});

test("项目请求缩减在模型保护、等待首次折叠和真实节省之间切换", () => {
  vi.stubGlobal("document", { body: {} });
  state.open = true;
  state.visible = false;
  state.hygiene = null;
  state.savedBytes = 0;
  const project = () => renderToStaticMarkup(createElement(ContextSavingIndicator, { sessionKey: "router-p-1", project: true }));
  state.saving = { requests: 0, latest: {}, project_compact_status: "ready" };
  expect(project()).toContain("请求缩减 已启用");
  expect(project()).toContain("本回合内分段取回原文");
  expect(project()).not.toContain("立即压缩");
  state.saving.project_compact_status = "off";
  expect(project()).toContain("请求缩减 未启用");
  state.saving.project_compact_status = "unknown";
  expect(project()).toContain("请求缩减 待检测");
  render({ enabled: false, state: "disabled" }, {}, { project_compact_status: "ready" });
  expect(project()).toContain("请求缩减 50.9k");
  state.saving.project_compact_status = "guarded";
  expect(project()).toContain("请求缩减 受限");
  expect(project()).not.toContain("请求缩减 50.9k");
  expect(project()).toContain("当前模型要求保留完整请求");
});

test("运行中使用工作台随工具进度返回的最新数字，不等整轮结束", () => {
  state.saving = { requests: 0, project_compact_status: "unknown" };
  state.savedBytes = 0;
  state.open = false;
  state.hygiene = null;
  state.visible = false;
  const html = renderToStaticMarkup(createElement(ContextSavingIndicator, {
    sessionKey: "router-p-1", project: true, pending: true,
    projectCompact: { status: "ready", saved_tokens: 1302, saved_bytes: 4213 },
  }));
  expect(html).toContain("请求缩减 1,302");
});
