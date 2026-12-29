import { useCallback, useEffect, useRef } from "react";
import { fetchGitBranches, type GitBranchesPayload } from "../services/git";
import { createBranchRequests } from "../shared/branchRequests";

/** Keeps only the latest request, including when a picker is closed or unmounted. */
export function useBranchLoader(
  setBranches: (value: GitBranchesPayload) => void,
  setLoading: (value: boolean) => void,
  setError: (value: string) => void,
  fallback: string,
) {
  const requests = useRef(createBranchRequests(fetchGitBranches)).current;
  const reset = useCallback(() => {
    requests.invalidate();
    setBranches({ branches: [] });
    setLoading(false);
    setError("");
  }, [requests, setBranches, setLoading, setError]);
  const load = useCallback((rootId: string, nodeId?: string) => requests.load(rootId, nodeId, {
    branches: setBranches, loading: setLoading, error: setError,
  }, fallback), [requests, fallback, setBranches, setLoading, setError]);
  useEffect(() => () => { requests.invalidate(); }, [requests]);
  return { load, reset };
}
