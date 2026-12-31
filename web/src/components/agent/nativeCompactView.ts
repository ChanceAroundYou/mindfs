import type { NativeCompact } from "../../services/agent/contextSaving";
import { formatBytes } from "./formatBytes";
export function nativeCompactView(value: NativeCompact) {
  return { status: value.status, count: String(value.results), latest: formatBytes(value.latest_saved_bytes), total: formatBytes(value.total_saved_bytes) };
}
