import { expect, test, vi } from "vitest";
import { selectSessionStatus } from "../src/shared/sessionStatus";
vi.mock("../src/components/agent/useCachedAgentIcon", () => ({
  useCachedAgentIcon: (fileName: string) => fileName,
}));

test("新的模型 ID 不继承旧模型名称、档位和快速模式", () => {
  const status = selectSessionStatus(
    [{ role: "agent", agent: "codex", model: "gpt-6-luna" }],
    { agent: "codex", model: "gpt-6.3-astra", model_display_name: "Astra", effort: "ultra", fast_service: "on" },
  );
  expect(status.model?.model).toBe("gpt-6-luna");
  expect(status.model?.modelDisplayName).toBeUndefined();
  expect(status.model?.effort).toBeUndefined();
  expect(status.model?.fastService).toBeUndefined();
});

test("不会把下一条用户请求的模型标作上一条执行结果的模型", () => {
  const status = selectSessionStatus([
    { role: "agent", agent: "codex", model: "gpt-6.1-terra", effort: "low" },
    { role: "user", agent: "codex", model: "gpt-6.3-astra" },
  ]);
  expect(status.model?.model).toBe("gpt-6.1-terra");
  expect(status.model?.effort).toBe("low");
});

test("状态栏只显示配置档，旧记录的供应商模型不能穿透", async () => {
  const { createElement } = await import("react");
  const { renderToStaticMarkup } = await import("react-dom/server");
  const { SessionViewerStatusBar } = await import("../src/components/session/SessionViewerStatusBar");
  for (const model of ["haiku", ""]) {
    const html = renderToStaticMarkup(createElement(SessionViewerStatusBar, {
      themeColor: "#336699",
      exchanges: [{ role: "agent", agent: "claude", model, model_display_name: "Qwen4-35B-A3B" }],
      session: { agent: "claude", model, model_display_name: "Qwen4-35B-A3B" },
    }));
    expect(html).not.toContain("Qwen4-35B-A3B");
    if (model) expect(html).toContain("haiku");
  }
});

test("切换 Agent 后发送即换图标，首段文字前也保留新选择", async () => {
  const { createElement } = await import("react");
  const { renderToStaticMarkup } = await import("react-dom/server");
  const { SessionViewerStatusBar } = await import("../src/components/session/SessionViewerStatusBar");
  const { SessionTypeIcon } = await import("../src/components/common/SessionTypeIcon");
  const previous = { role: "agent", agent: "claude", model: "haiku", effort: "high" };
  const sent = { role: "user", agent: "codex", model: "gpt-6-luna" };
  for (const pending_ack of [true, false]) {
    const session = { agent: "claude", pending: !pending_ack };
    const exchanges = [previous, { ...sent, pending_ack }];
    const status = selectSessionStatus(exchanges, session);
    expect(status.agent).toBe("codex");
    expect(status.model?.model).toBe("gpt-6-luna");
    expect(status.model?.effort).toBeUndefined();
    const html = renderToStaticMarkup(createElement(SessionViewerStatusBar, {
      exchanges, session, themeColor: "#336699",
    }));
    expect(html).toMatch(/Codex|codex\.svg/);
    expect(html).not.toContain("haiku");
    const badge = renderToStaticMarkup(createElement(SessionTypeIcon, { type: "chat", agent: status.agent }));
    expect(badge).toMatch(/Codex|codex\.svg/);
  }
  expect(selectSessionStatus([previous, sent], { agent: "claude", pending: false }).agent).toBe("claude");
});
