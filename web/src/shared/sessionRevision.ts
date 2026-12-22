import { scopeSessionKey } from './scope';

type Revision = { epoch?: string; revision?: number };
type NodeClock = {
  epoch: string;
  retired: Set<string>;
  snapshot: number;
  events: Map<string, number>;
  generation: number;
};
const clocks = new Map<string, NodeClock>();

function clock(nodeId: string): NodeClock {
  let value = clocks.get(nodeId);
  if (!value) {
    value = { epoch: '', retired: new Set(), snapshot: -1, events: new Map(), generation: 0 };
    clocks.set(nodeId, value);
  }
  return value;
}

export function versioned(payload: Revision | null | undefined): boolean {
  return !!payload?.epoch && Number.isSafeInteger(payload.revision) && payload.revision! >= 0;
}

function enterEpoch(state: NodeClock, epoch: string): boolean {
  if (state.epoch === epoch) return true;
  if (state.retired.has(epoch)) return false;
  if (state.epoch) state.retired.add(state.epoch);
  state.epoch = epoch;
  state.snapshot = -1;
  state.events.clear();
  return true;
}

/** WS 只提交一个会话。不能丢掉同节点上稍迟到达的另一会话的完成事件。 */
export function acceptSessionRevision(nodeId: string, root: string, key: string, payload: Revision): boolean {
  const state = clock(nodeId);
  if (versioned(payload)) {
    if (!enterEpoch(state, payload.epoch!)) return false;
    const scope = scopeSessionKey(nodeId, root, key);
    const revision = payload.revision!;
    if (revision < state.snapshot || revision <= (state.events.get(scope) ?? -1)) return false;
    state.events.set(scope, revision);
  }
  state.generation++;
  return true;
}

/** 拉取前捕获本地代次。老节点不带协议版本时，WS 之后才返回的在途旧请求不提交。 */
export function beginReplySnapshot(nodeId: string): (payload: Revision) => boolean {
  const state = clock(nodeId);
  const { generation } = state;
  return payload => {
    if (!versioned(payload)) return state.generation === generation;
    if (state.generation !== generation && state.epoch !== payload.epoch) return false;
    if (!enterEpoch(state, payload.epoch!)) return false;
    const revision = payload.revision!;
    if (revision < state.snapshot) return false;
    for (const seen of state.events.values()) if (seen > revision) return false;
    state.snapshot = revision;
    // 304 与 200 共用同一条路径。已收过的同版本事件仍需防重；
    // 低于快照的事件由节点水位拦截，才可以回收。
    for (const [scope, seen] of state.events) if (seen < revision) state.events.delete(scope);
    return true;
  };
}
