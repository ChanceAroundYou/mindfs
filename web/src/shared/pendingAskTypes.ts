// 统一待办（pending_asks）的跨节点数据模型与纯函数。
//
// 全局待办接口按节点扇出：每个节点返回自己库里的 action 审批（含无任务、无源会话的
// 待办），前端给每条打上 `_nodeId` / `_nodeName` 才能把回答送回原节点。节点失败时
// 只保留该节点的旧快照，绝不整体替换其它节点已经拿到的数据。
import type { PendingAskPayload } from "./taskTypes";

export type PendingAskNodeItem = PendingAskPayload & {
  task_number?: number;
  task_name?: string;
  /** 审批回答必填的根；全局待办响应会带上。 */
  root_id?: string;
  action_kind?: string;
  action_reason?: string;
  /** 前端传输层打标：这条待办属于哪个节点连接。 */
  _nodeId?: string;
  _nodeName?: string;
};

export type PendingAskNodeTarget = {
  id: string;
  name?: string;
};

export type PendingAskNodeFetch = {
  nodeId: string;
  nodeName?: string;
  ok: boolean;
  asks: PendingAskNodeItem[];
  error?: string;
};

export type PendingAskNodeBucket = {
  nodeName?: string;
  asks: PendingAskNodeItem[];
};

export type PendingAskBuckets = Record<string, PendingAskNodeBucket>;

export function hasNewLocalActionApproval(
  previous: PendingAskBuckets,
  next: PendingAskBuckets,
  nodeId: string,
): boolean {
  const localNodeId = String(nodeId || "").trim();
  if (!localNodeId) return false;
  const before = previous[localNodeId];
  const after = next[localNodeId];
  if (!before || !after) return false;
  const seen = new Set(before.asks.map(ask => ask.id));
  return after.asks.some((ask) => ask.source === "action_gate" && ask.kind === "approval" && !seen.has(ask.id));
}

/** 节点全集去重；冷启动 getNodes() 为空时回退到当前激活节点（空 id = appURL 走激活节点）。 */
export function collectPendingAskTargets(
  nodes: Array<{ id?: string; name?: string }> | null | undefined,
  fallbackNodeId?: string | null,
): PendingAskNodeTarget[] {
  const seen = new Set<string>();
  const out: PendingAskNodeTarget[] = [];
  for (const node of nodes || []) {
    const id = String(node?.id ?? "").trim();
    if (!id || seen.has(id)) continue;
    seen.add(id);
    const name = String(node?.name ?? "").trim();
    out.push(name ? { id, name } : { id });
  }
  if (out.length === 0) {
    const fallback = String(fallbackNodeId ?? "").trim();
    out.push({ id: fallback });
  }
  return out;
}

/**
 * 按节点合并结果：成功节点替换自己的桶，失败节点保留上一轮快照，
 * 已经不在节点清单里的桶删除。调用方传进来的 results 必须覆盖当前目标全集。
 */
export function mergePendingAskBuckets(
  prev: PendingAskBuckets,
  results: PendingAskNodeFetch[],
): PendingAskBuckets {
  const next: PendingAskBuckets = {};
  for (const result of results || []) {
    const key = String(result.nodeId ?? "").trim();
    if (result.ok) {
      next[key] = {
        ...(result.nodeName ? { nodeName: result.nodeName } : {}),
        asks: Array.isArray(result.asks) ? result.asks : [],
      };
    } else if (prev && prev[key]) {
      next[key] = prev[key];
    }
  }
  return next;
}

export function flattenPendingAsks(buckets: PendingAskBuckets): PendingAskNodeItem[] {
  const out: PendingAskNodeItem[] = [];
  for (const key of Object.keys(buckets || {})) {
    out.push(...(buckets[key]?.asks || []));
  }
  return out;
}

export function isApprovalPendingAsk(ask: PendingAskPayload): boolean {
  const kind = String(ask?.kind || "").trim();
  return !kind || kind === "approval";
}

/** 会话页只展示属于当前会话的审批待办；节点/根已知时才参与过滤，避免串节点。 */
export function selectSessionPendingAsks(
  asks: PendingAskNodeItem[],
  scope: { sessionKey?: string | null; rootId?: string | null; nodeId?: string | null },
): PendingAskNodeItem[] {
  const sessionKey = String(scope?.sessionKey ?? "").trim();
  if (!sessionKey) return [];
  const rootId = String(scope?.rootId ?? "").trim();
  const nodeId = String(scope?.nodeId ?? "").trim();
  return (asks || []).filter((ask) => {
    if (!ask?.id || !isApprovalPendingAsk(ask)) return false;
    const askSession = String(ask.session_key ?? "").trim();
    if (!askSession) return false;
    // 会话键可能是带节点前缀的复合键（node::root::key），裸键与后缀都要认。
    if (askSession !== sessionKey && !sessionKey.endsWith(`::${askSession}`)) return false;
    if (rootId && ask.root_id && String(ask.root_id).trim() !== rootId) return false;
    if (nodeId && ask._nodeId && String(ask._nodeId).trim() !== nodeId) return false;
    return true;
  });
}

/** 触发全局待办重拉的 WS 信号：待办变更或断线重连后的整表补齐。 */
export function isPendingAskRefreshEvent(eventType: string): boolean {
  return eventType === "task.updated" || eventType === "pending_asks.changed" || eventType === "ws.reconnected";
}
