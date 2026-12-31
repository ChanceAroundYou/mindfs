import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it, vi } from "vitest";
const h = vi.hoisted(() => ({ saving: null as any, state: { nodeId: "fn", available: true, enabled: true, busy: false, error: "" } }));
vi.mock("../src/i18n/index", () => ({ useI18n: () => ({ t: (key: string, p?: Record<string, string>) => `${key}${p ? JSON.stringify(p) : ""}` }) }));
vi.mock("../src/components/agent/useContextSaving", () => ({ useContextSaving: () => ({ saving: h.saving, open: true, loading: false, error: "", savedBytes: 0, hygiene: null, visible: !!h.saving?.native_compact, setOpen: vi.fn(), handleOpen: vi.fn(), compact: vi.fn() }) }));
vi.mock("../src/components/agent/AgentStatusDialog", () => ({ AgentStatusDialog: ({ children }: { children: React.ReactNode }) => React.createElement("div", null, children) }));
vi.mock("../src/components/settings/useNativeCompact", () => ({ useNativeCompact: () => ({ selectedNode: "fn", nodeName: "Worker", state: h.state, current: true, save: vi.fn() }) }));
import { ContextSavingIndicator } from "../src/components/agent/ContextSavingIndicator";
import { NativeCompactSection } from "../src/components/settings/NativeCompactSection";
const t = (key: string, p?: Record<string, string>) => `${key}${p ? JSON.stringify(p) : ""}`;
it("renders the capsule and retained records even when disabled", () => {
  h.saving = { native_compact: { status: "off", results: 2, latest_saved_bytes: 1024, total_saved_bytes: 2048 } };
  const html = renderToStaticMarkup(React.createElement(ContextSavingIndicator, { sessionKey: "s" }));
  expect(html).toContain("nativeCompact.off");
  expect(html).toContain("nativeCompact.results");
  expect(html).toContain("1 KB");
  expect(html).toContain("2 KB");
});
it("renders enabled and unavailable node settings", () => {
  const render = () => renderToStaticMarkup(React.createElement(NativeCompactSection, { t: t as any, nodeId: "fn" }));
  h.state = { nodeId: "fn", available: true, enabled: true, busy: false, error: "" };
  expect(render()).toContain('aria-checked="true"');
  expect(render()).toContain("Worker");
  h.state = { ...h.state, available: false };
  expect(render()).toContain("nativeCompact.unavailable");
  expect(render()).toContain('aria-checked="false"');
  expect(render()).toContain("disabled");
});

it("renders ready state before any result and the latest reduction after a hit", () => {
  h.saving = { native_compact: { status: "ready", results: 0, latest_saved_bytes: 0, total_saved_bytes: 0 } };
  let html = renderToStaticMarkup(React.createElement(ContextSavingIndicator, { sessionKey: "s" }));
  expect(html).toContain("nativeCompact.ready");
  expect(html).not.toContain("nativeCompact.badge");
  h.saving.native_compact = { status: "ready", results: 1, latest_saved_bytes: 42, total_saved_bytes: 42 };
  html = renderToStaticMarkup(React.createElement(ContextSavingIndicator, { sessionKey: "s" }));
  expect(html).toContain("nativeCompact.badge");
  expect(html).toContain("42 B");
});
