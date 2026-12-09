import type { AgentStatus } from "../../shared/agentTypes";
import {
  claudeModelBase,
  isClaudeAliasModelName,
  strip1MSuffix,
} from "../../shared/modelName";

export { claudeModelBase, isClaudeAliasModelName, strip1MSuffix };

export function hasAgentOptions(agent?: AgentStatus): boolean {
  const isClaude = String(agent?.name || "").trim().toLowerCase() === "claude";
  return !!(
    agent &&
    ((agent.models?.length ?? 0) > 0 ||
      (agent.modes?.length ?? 0) > 0 ||
      (agent.efforts?.length ?? 0) > 0 ||
      agent.supports_fast_service ||
      isClaude)
  );
}

export function parseAgentErrorMessage(error?: string): string {
  const raw = String(error || "").trim();
  if (!raw) {
    return "";
  }

  try {
    const parsed = JSON.parse(raw) as {
      message?: unknown;
    };
    return typeof parsed.message === "string" && parsed.message.trim()
      ? parsed.message.trim()
      : raw;
  } catch {
    return raw;
  }
}

export function parseAgentErrorDetails(error?: string): string[] {
  const raw = String(error || "").trim();
  if (!raw) {
    return [];
  }

  try {
    const parsed = JSON.parse(raw) as {
      data?: unknown;
    };
    if (parsed.data === undefined) {
      return [];
    }

    if (Array.isArray(parsed.data)) {
      return parsed.data.map((item) => String(item)).filter(Boolean);
    }

    if (parsed.data && typeof parsed.data === "object") {
      if (
        Array.isArray((parsed.data as { authMethods?: unknown }).authMethods)
      ) {
        return (
          parsed.data as {
            authMethods: Array<{ name?: unknown; description?: unknown }>;
          }
        ).authMethods
          .map((item) => {
            const name = typeof item?.name === "string" ? item.name.trim() : "";
            const description =
              typeof item?.description === "string"
                ? item.description.trim()
                : "";
            if (name && description) {
              return `${name}: ${description}`;
            }
            return name || description;
          })
          .filter(Boolean);
      }
      return Object.entries(parsed.data as Record<string, unknown>).map(
        ([key, value]) => {
          if (typeof value === "string") {
            return `${key}: ${value}`;
          }
          return `${key}: ${JSON.stringify(value)}`;
        },
      );
    }

    return [String(parsed.data)];
  } catch {
    return [];
  }
}
