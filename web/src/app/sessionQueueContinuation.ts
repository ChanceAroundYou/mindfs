import type { QueuedUserMessage } from "../shared/sessionTypes";

/** Only an ordinary queued turn guarantees a continuation after session.done. */
export function hasQueuedContinuation(queue: QueuedUserMessage[], frozen: boolean, hidden?: Set<string>): boolean {
  if (hidden?.size) return true;
  if (frozen || queue.some(item => item.steer_state === "sending")) return false;
  return queue.some(item => !item.steer_token && (!item.steer_state || item.steer_state === "rejected"));
}
