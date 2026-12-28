export type SessionWindowRefreshEvent = {
  rootId: string;
  nodeId?: string;
  sessionKey: string;
  reason: "manual_sync";
};

const listeners = new Set<(event: SessionWindowRefreshEvent) => void>();

export function notifySessionWindowRefresh(event: SessionWindowRefreshEvent): void {
  listeners.forEach((listener) => listener(event));
}

export function subscribeSessionWindowRefresh(
  listener: (event: SessionWindowRefreshEvent) => void,
): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
