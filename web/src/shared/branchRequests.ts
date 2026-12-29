import type { GitBranchesPayload } from "../services/git";

type Setters = {
  branches: (value: GitBranchesPayload) => void;
  loading: (value: boolean) => void;
  error: (value: string) => void;
};

export function createBranchRequests(fetchBranches: (rootId: string, nodeId?: string) => Promise<GitBranchesPayload>) {
  let sequence = 0;
  return {
    invalidate() { sequence++; },
    async load(rootId: string, nodeId: string | undefined, setters: Setters, fallback: string) {
      const id = ++sequence;
      setters.branches({ branches: [] });
      setters.loading(true);
      setters.error("");
      try {
        const result = await fetchBranches(rootId, nodeId);
        if (id === sequence) setters.branches(result);
      } catch (error) {
        if (id === sequence) setters.error(error instanceof Error ? error.message : fallback);
      } finally {
        if (id === sequence) setters.loading(false);
      }
    },
  };
}
