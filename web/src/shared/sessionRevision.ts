import { scopeSessionKey } from './scope';

type Revision = { epoch?: string; revision?: number; completion_seq?: number };
type NodeClock = {
  epoch: string;
  retired: Set<string>;
  snapshot: number;
  events: Map<string, number>;
  generation: number;
  ledgerHead: number;
  reconcile: boolean;
  consumed: Map<string, number>;
  active: Set<string>;
};
const clocks = new Map<string, NodeClock>();

function clock(nodeId: string): NodeClock {
  let value = clocks.get(nodeId);
  if (!value) {
    value = { epoch: '', retired: new Set(), snapshot: -1, events: new Map(), generation: 0, ledgerHead: -1, reconcile: false, consumed: new Map(), active: new Set() };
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
  state.reconcile ||= state.ledgerHead >= 0;
  state.ledgerHead = -1;
  state.consumed.clear();
  state.active.clear();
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

/** 快照裁决运行状态，不代表已经消费了同节点每个会话的完成。 */
export function acceptCompletion(node: string, root: string, key: string, payload: Revision): boolean | "settle" {
  if (!versioned(payload)) return acceptSessionRevision(node, root, key, payload);
  const state = clock(node);
  if (!enterEpoch(state, payload.epoch!)) return false;
  const scope = scopeSessionKey(node, root, key);
  const rev = payload.revision!;
  if (rev <= (state.events.get(scope) ?? -1) ||
      (rev <= state.snapshot && state.active.has(scope))) return false;
  const seq = payload.completion_seq;
  const seen = state.consumed.get(scope) ?? 0;
  if (seq && seq < seen) return false;
  state.events.set(scope, rev);
  state.generation++;
  if (seq && Number.isSafeInteger(seq)) {
    // HTTP 已提醒，但没有处理 WS 的 pending、取消状态和权威时间。
    if (seq === seen) return "settle";
    state.consumed.set(scope, seq);
  }
  return true;
}

export function completionQuery(node: string): string {
  const head = clock(node).ledgerHead;
  return head < 0 ? '' : `&completed_since=${head}`;
}

type CompletionRow = { seq: number; rootId: string; sessionKey: string; kind?: string;
  silent?: boolean; subSession?: boolean; read?: boolean };
type Ledger = { completedEpoch?: string; completedSeq?: number; completed?: CompletionRow[] };

/** 只在快照通过仲裁后调用。WS 不能跳推连续游标，前面可能还有别的会话。 */
export function consumeLedger(node: string, payload: Ledger, pending: Record<string, boolean>) {
  const state = clock(node);
  const head = payload.completedSeq;
  const rows = new Map<string, CompletionRow>();
  const unchanged = { rows, gap: false };
  if (!payload.completedEpoch || state.epoch !== payload.completedEpoch || head == null ||
      !Number.isSafeInteger(head) || head < 0 || head < state.ledgerHead) return unchanged;
  // 原始序号包含看板任务。过滤前检查连续性，空环也可能已经丢失整个区间。
  let gap = state.reconcile;
  state.reconcile = false;
  if (state.ledgerHead >= 0 && head > state.ledgerHead) {
    gap ||= !Array.isArray(payload.completed) || payload.completed.length !== head - state.ledgerHead ||
      payload.completed.some((row, i) => row?.seq !== state.ledgerHead + i + 1);
  }
  if (state.ledgerHead >= 0 && Array.isArray(payload.completed)) {
    for (const row of payload.completed) {
      if (!row?.rootId || !row.sessionKey || row.kind || !Number.isSafeInteger(row.seq) ||
          row.seq <= state.ledgerHead || row.seq > head) continue;
      const scope = scopeSessionKey(node, row.rootId, row.sessionKey);
      // 同一会话只对最后一轮做一次 UI 收尾，不能用上一轮覆盖已启动的下一轮。
      if (!pending[scope]) rows.set(scope, row);
    }
  }
  state.ledgerHead = head;
  // 播种头和被过滤的账本行不代表已消费；仅按实际处理的会话去重。
  for (const [key, row] of rows) {
    if (row.seq <= (state.consumed.get(key) ?? 0)) rows.delete(key);
    else state.consumed.set(key, row.seq);
  }
  return { rows, gap };
}

/** 拉取前捕获本地代次。老节点不带协议版本时，WS 之后才返回的在途旧请求不提交。 */
export function beginReplySnapshot(nodeId: string): (payload: Revision & { sessions?: Array<{rootId: string; sessionKey: string; active?: boolean; status?: string; background?: boolean}> }) => boolean {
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
    state.active.clear();
    for (const row of payload.sessions ?? []) {
      if (!row.background && (row.active || row.status === 'replying')) {
        state.active.add(scopeSessionKey(nodeId, row.rootId, row.sessionKey));
      }
    }
    return true;
  };
}
