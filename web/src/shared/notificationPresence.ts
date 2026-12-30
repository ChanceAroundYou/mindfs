/** A foreground page owns notifications only while its live WS is on its self node. */
export function isForegroundSelfNode(
  nodeId: string | null | undefined,
  selfNodeId: string | null | undefined,
  visible: boolean,
  connected: boolean,
): boolean {
  const node = String(nodeId || "").trim();
  const self = String(selfNodeId || "").trim();
  return visible && connected && !!node && !!self && node === self;
}
