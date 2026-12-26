import { expect, test } from "vitest";
import { selectSessionStatus } from "../src/shared/sessionStatus";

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

test("Claude 子代理执行模型与配置档分开显示", () => {
  const status = selectSessionStatus(
    [{ role: "agent", agent: "claude", model: "haiku", model_display_name: "Qwen4-35B-A3B" }],
    { agent: "claude", model: "fable", effort: "high" },
  );
  expect(status.model?.model).toBe("haiku");
  expect(status.model?.modelDisplayName).toBe("Qwen4-35B-A3B");
  expect(status.model?.effort).toBeUndefined();
});
