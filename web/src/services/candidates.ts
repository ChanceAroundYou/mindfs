import { appURL } from "./net/base";
import { getRootNodeId } from "./net/rootNode";
import { protectedJSON } from "./net/api";
import { controlPath } from "./net/controlPlane";

export type { CandidateItem, CandidateItemType, CandidateType } from "../shared/candidateTypes";
import type { CandidateItem, CandidateType } from "../shared/candidateTypes";

export async function fetchCandidates(params: {
  rootId: string;
  type: CandidateType;
  query: string;
  agent?: string;
  signal?: AbortSignal;
  nodeId?: string;
}): Promise<CandidateItem[]> {
  const search = new URLSearchParams();
  search.set("root", params.rootId);
  search.set("type", params.type);
  if (params.query) {
    search.set("q", params.query);
  }
  if (params.type === "skill" && params.agent) {
    search.set("agent", params.agent);
  }
  const url = params.type === "prompt"
    ? controlPath("/api/candidates", search)
    : appURL("/api/candidates", search, params.nodeId || getRootNodeId(params.rootId));
  const data = await protectedJSON<any[]>(url, {
    signal: params.signal,
  });
  return Array.isArray(data) ? data : [];
}
