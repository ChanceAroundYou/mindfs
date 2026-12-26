import { describe, expect, it } from "vitest";
import { collabToolConfig, collabToolNeedsRemoteDetails, collabToolOutput, isCollabToolMeta, isSubagentTaskMeta } from "../src/components/stream/collabToolDetails";

describe("collab tool execution details", () => {
  it("keeps the prompt separate and displays the returned result", () => {
    const meta = {
      tool: "spawnAgent",
      prompt: "Inspect the failing test",
      result: { status: "completed", summary: "The test failed because config is missing." },
    };

    expect(collabToolOutput(meta, [{ type: "text", text: meta.prompt }])).toEqual([
      JSON.stringify(meta.result, null, 2),
    ]);
  });

  it("requests full details when replay only has the initial prompt", () => {
    const meta = { tool: "spawnAgent", prompt: "Inspect the failing test" };

    expect(collabToolNeedsRemoteDetails(meta, [{ type: "text", text: meta.prompt }])).toBe(true);
    expect(collabToolNeedsRemoteDetails({ ...meta, result: "Found the issue." }, [{ type: "text", text: meta.prompt }])).toBe(false);
    expect(collabToolNeedsRemoteDetails({ tool: "wait", prompt: "Wait for agent" }, [])).toBe(false);
  });

  it("uses streamed content when no separate result field exists", () => {
    expect(collabToolOutput({ prompt: "Prompt" }, [
      { type: "text", text: "Prompt" },
      { type: "text", text: "Agent completed the requested work." },
    ])).toEqual(["Agent completed the requested work."]);
  });

  it("recognizes subAgentActivity and shows only the child model fields", () => {
    expect(isCollabToolMeta({ rawType: "subAgentActivity" })).toBe(true);
    expect(isCollabToolMeta({ rawType: "collabToolCall" })).toBe(true);
    expect(collabToolConfig({ model: "gpt-5-codex", reasoningEffort: "high" })).toEqual({ model: "gpt-5-codex", effort: "high" });
    expect(collabToolConfig({ model: " ", reasoningEffort: undefined })).toEqual({ model: "", effort: "" });
    expect(isSubagentTaskMeta({ rawType: "claude_task" })).toBe(true);
    expect(isSubagentTaskMeta({ rawType: "claude_task", model: "haiku", reasoningEffort: "high" })).toBe(true);
    expect(isSubagentTaskMeta({ rawType: "assistant" })).toBe(false);
  });
});

it("prefers the reported Claude child model to its selector", () => {
  expect(collabToolConfig({ model: "haiku", modelDisplayName: "Qwen4-35B-A3B" }).model).toBe("Qwen4-35B-A3B");
});
