import { useCallback, useMemo } from "react";
import { fetchManagedAgentFile, fetchManagedAgentFiles, saveManagedAgentFile } from "../../services/agent/managedAgents";

export function useManagedAgentFiles() {
  const list = useCallback(() => fetchManagedAgentFiles(), []);
  const read = useCallback((name: string) => fetchManagedAgentFile(name), []);
  const save = useCallback((input: { name: string; content: string; baseSHA256: string }) => saveManagedAgentFile(input), []);
  return useMemo(() => ({ list, read, save }), [list, read, save]);
}
