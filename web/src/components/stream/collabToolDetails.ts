import type { ToolCallContentItem } from "../../shared/sessionTypes";

function formatResult(value: unknown): string {
  if (typeof value === "string") return value.trim();
  if (value === null || value === undefined || value === false) return "";
  if (typeof value === "number" || typeof value === "boolean") return String(value);
  try {
    return JSON.stringify(value, null, 2).trim();
  } catch {
    return String(value).trim();
  }
}

export function collabToolPrompt(meta?: Record<string, unknown>): string {
  return typeof meta?.prompt === "string" ? meta.prompt.trim() : "";
}

export function isCollabToolMeta(meta?: Record<string, unknown>): boolean {
  return meta?.rawType === "collabToolCall" || meta?.rawType === "subAgentActivity" || meta?.type === "collabAgentToolCall";
}

export function isSubagentTaskMeta(meta?: Record<string, unknown>): boolean {
  return meta?.rawType === "claude_task";
}

export function collabToolConfig(meta?: Record<string, unknown>): { model: string; effort: string } {
  return {
    model: (typeof meta?.modelDisplayName === "string" ? meta.modelDisplayName.trim() : "") ||
      (typeof meta?.model === "string" ? meta.model.trim() : ""),
    effort: typeof meta?.reasoningEffort === "string" ? meta.reasoningEffort.trim() : "",
  };
}

/** Extract the final/streamed result without echoing the prompt as output. */
export function collabToolOutput(meta?: Record<string, unknown>, content?: ToolCallContentItem[]): string[] {
  const prompt = collabToolPrompt(meta);
  const candidates = [
    ...(content || []).map((item) => (item.type === "text" ? item.text || "" : "")),
    formatResult(meta?.output),
    formatResult(meta?.result),
  ];
  const seen = new Set<string>();
  return candidates
    .map((candidate) => candidate.trim())
    .filter((candidate) => {
      if (!candidate || candidate === prompt || seen.has(candidate)) return false;
      seen.add(candidate);
      return true;
    });
}

export function collabToolNeedsRemoteDetails(
  meta?: Record<string, unknown>,
  content?: ToolCallContentItem[],
): boolean {
  if (typeof meta?.tool === "string" && meta.tool.trim() === "wait") return false;
  return collabToolOutput(meta, content).length === 0;
}
