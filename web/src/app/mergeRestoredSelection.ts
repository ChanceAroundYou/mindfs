import type { SessionItem, toSessionItem } from "./appSession";
import type { Session } from "../services/session";

/** A late restore must never replace another selection, even across same-named roots. */
export function mergeRestoredSelection(
  prev: SessionItem | null, currentRoot: string | null | undefined, rootID: string,
  key: string, restored: Session, convert: typeof toSessionItem, nodeID?: string | null,
) {
  if (!prev || (prev.key || prev.session_key) !== key || (prev.root_id || currentRoot) !== rootID) return prev;
  const source = nodeID || (restored as Session & { _nodeId?: string })._nodeId;
  if (source && prev._nodeId && source !== prev._nodeId) return prev;
  return convert(rootID, {
    ...prev, ...restored, key, session_key: key, root_id: rootID,
    ...(source ? { _nodeId: source } : {}),
  });
}
