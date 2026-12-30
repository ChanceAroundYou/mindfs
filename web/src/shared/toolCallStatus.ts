export function isRunningStatus(status?: string): boolean {
  const value = status?.toLowerCase();
  return value === "running" || value === "pending" || value === "in_progress";
}

// A sealed turn with no recorded result is unknown. Fetching old details or
// replaying progress must not start its pulse again, even after remounting.
export function shouldPreserveDisplayStatus(current?: string, incoming?: string): boolean {
  if (!current || !isRunningStatus(incoming)) return false;
  return ["unknown", "interrupted", "complete", "completed", "success", "failed", "error", "cancelled", "canceled"]
    .includes(current.toLowerCase());
}
