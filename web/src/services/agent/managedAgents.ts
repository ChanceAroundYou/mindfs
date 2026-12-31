import { controlPath } from "../net/controlPlane";
import { protectedJSON } from "../net/api";
import type { ManagedAgentFiles } from "../../shared/agentTypes";

export type { ManagedAgentFiles } from "../../shared/agentTypes";
export type ManagedAgentFile = { name: string; content: string; sha256: string };

export function fetchManagedAgentFiles(): Promise<ManagedAgentFiles> {
  return protectedJSON<ManagedAgentFiles>(controlPath("/api/control-plane/agents"), { cache: "no-store" });
}

export function fetchManagedAgentFile(name: string): Promise<ManagedAgentFile> {
  const query = new URLSearchParams({ name });
  return protectedJSON<ManagedAgentFile>(controlPath(`/api/control-plane/agents/file?${query.toString()}`), { cache: "no-store" });
}

export function saveManagedAgentFile(input: { name: string; content: string; baseSHA256: string }): Promise<{ name: string; sha256: string }> {
  return protectedJSON(controlPath("/api/control-plane/agents/file"), {
    method: "PUT",
    headers: { "Content-Type": "application/json", "X-MindFS-Local": "1" },
    body: JSON.stringify({ name: input.name, content: input.content, base_sha256: input.baseSHA256 }),
  });
}
