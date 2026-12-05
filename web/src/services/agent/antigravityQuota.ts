import { protectedJSON } from "../net/api";
import { appPath, appendQuery } from "../net/base";

/** One window printed by `agy -p /quota` (weekly or five hour). */
export type AntigravityQuotaWindow = {
  id: string;
  label?: string;
  used_percent: number;
  window_duration_mins?: number;
  resets_at?: number;
};

/** One model family, for example "Gemini Models". */
export type AntigravityQuotaBucket = {
  name: string;
  windows: AntigravityQuotaWindow[];
};

export type AntigravityQuotaStatus = {
  available: boolean;
  buckets: AntigravityQuotaBucket[];
  fetched_at?: number;
};

export async function fetchAntigravityQuota(
  agent = "antigravity",
  nodeId?: string,
): Promise<AntigravityQuotaStatus> {
  const params = new URLSearchParams({ agent });
  return protectedJSON<AntigravityQuotaStatus>(
    appendQuery(appPath("/api/agents/antigravity/quota", nodeId), params),
  );
}