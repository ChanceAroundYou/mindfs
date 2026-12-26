/**
 * 会话列表的写入语义（状态归一后的唯一写入口）。
 *
 * 原先 25 处会话列表 reducer 各自决定「并入还是替换、要不要重盖置顶、
 * 要不要重排」，同一件事在列表加载 / 流式实时 / 归档导入 / 发送草稿四条线上各写一遍，
 * 这是陈旧副本与跨节点误清的主要来源（见 docs/agent/rules/frontend/data-flow.md、
 * memory `multi-node-state-merge-rule`）。
 *
 * 这里把每一种意图命名成一个纯函数：写入口只有一处（`useAppSessionListState`），
 * 语义与不变量只在这一份代码里，调用方只能声明意图，不能自己拼 reducer。
 */
import { mergeSessionItems } from "../services/session/sessionListMerge";
import type { MultiProjectSessionGroup, SessionItem } from "./appSession";

/** 置顶快照的应用口（来自 `useAppSessionPins`，唯一来源是 pins 服务）。 */
export type ApplyPinsSnapshot = (items: SessionItem[], rootId: string) => SessionItem[];

/** 列表条目谓词与补丁：调用方给意图，顺序与重排规则由本模块决定。 */
export type SessionItemMatch = (item: SessionItem) => boolean;
export type SessionItemPatch = (item: SessionItem) => SessionItem;

/** 列表项的键：与 sessionListMerge / 各处 `item.key || item.session_key` 一致。 */
export function sessionListItemKey(item: SessionItem): string {
  return String(item.key || item.session_key || "");
}

/**
 * 增量并入：绝不整体替换。
 * 节点失败或旁路轮询只带回自己那部分数据，整体替换会误清其他节点的状态。
 */
export function writeMergeIncoming(current: SessionItem[], incoming: SessionItem[]): SessionItem[] {
  return mergeSessionItems(current, incoming);
}

/** 整页替换（第一页加载）：以空基线合并后必须重盖置顶快照。 */
export function writeReplacePage(
  incoming: SessionItem[],
  applyPins: ApplyPinsSnapshot,
  rootId: string,
): SessionItem[] {
  return applyPins(mergeSessionItems([] as SessionItem[], incoming), rootId);
}

/** 增量刷新（分页 / 手动刷新 / WS 触发的重拉）：并入既有列表后重盖置顶快照。 */
export function writeMergePage(
  current: SessionItem[],
  incoming: SessionItem[],
  applyPins: ApplyPinsSnapshot,
  rootId: string,
): SessionItem[] {
  return applyPins(mergeSessionItems(current, incoming), rootId);
}

/**
 * 整页替换但继承旧列表已知的 `context_window`：列表接口不返回它，
 * 直接替换会让上下文徽标闪没（WS `message_done` 才是它的来源）。
 */
export function writeReplacePageKeepContext(
  current: SessionItem[],
  incoming: SessionItem[],
  applyPins: ApplyPinsSnapshot,
  rootId: string,
): SessionItem[] {
  const previousContext = new Map(
    current
      .filter((item) => item.context_window)
      .map((item) => [sessionListItemKey(item), item.context_window]),
  );
  const merged = mergeSessionItems([] as SessionItem[], incoming).map((item) => {
    const inherited = previousContext.get(sessionListItemKey(item));
    return inherited ? { ...item, context_window: inherited } : item;
  });
  return applyPins(merged, rootId);
}

/** 清空列表：换根 / 换节点时的列表重置，语义上等价于「本根尚无会话」。 */
export function writeClearPage(): SessionItem[] {
  return [];
}

/** 就地补丁：保持列表顺序与排序规则不变，只换 matched 条目的字段。 */
export function writePatchItems(
  current: SessionItem[],
  match: SessionItemMatch,
  patch: SessionItemPatch,
): SessionItem[] {
  return current.map((item) => (match(item) ? patch(item) : item));
}

/**
 * 补丁后只在「真的变了」时重新规范化（重排 + 去重）。
 * 流式推进用这条：状态前进过的帧要按 sessionListMerge 的比较器重排，
 * 没推进的帧必须返回原列表，否则每一帧事件都会白渲染一次。
 */
export function writeCanonicalPatch(
  current: SessionItem[],
  match: SessionItemMatch,
  patch: SessionItemPatch,
): SessionItem[] {
  let changed = false;
  const next = current.map((item) => {
    if (!match(item)) return item;
    const patched = patch(item);
    if (patched !== item) changed = true;
    return patched;
  });
  return changed ? mergeSessionItems(next, []) : current;
}

/** 按谓词移除（删除、归档移出列表、临时条目回收）。 */
export function writeRemoveItems(current: SessionItem[], match: SessionItemMatch): SessionItem[] {
  return current.filter((item) => !match(item));
}

/** Patch a session snapshot in the multi-project tree without touching sibling nodes. */
export function writePatchMultiProjectSession(
  groups: MultiProjectSessionGroup[],
  rootId: string,
  sessionKey: string,
  nodeId: string,
  patch: SessionItemPatch,
): MultiProjectSessionGroup[] {
  let changed = false;
  const next = groups.map((group) => {
    if (group.rootId !== rootId || (nodeId && group._nodeId && group._nodeId !== nodeId)) return group;
    let groupChanged = false;
    const sessions = group.sessions.map((item) => {
      if (sessionListItemKey(item) !== sessionKey) return item;
      const updated = patch(item);
      if (updated !== item) groupChanged = true;
      return updated;
    });
    if (!groupChanged) return group;
    changed = true;
    return { ...group, sessions };
  });
  return changed ? next : groups;
}

/**
 * 会话列表的写入口形状：state 层唯一实现，其他模块只拿到它。
 * 成员身份稳定（不随置顶快照变化），与原先直接传状态 setter 的依赖数组等价。
 */
export type SessionListWrites = {
  mergeIncoming: (incoming: SessionItem[]) => void;
  replacePage: (incoming: SessionItem[], rootId: string) => void;
  mergePage: (incoming: SessionItem[], rootId: string) => void;
  replacePageKeepContext: (incoming: SessionItem[], rootId: string) => void;
  clearPage: () => void;
  patchItems: (match: SessionItemMatch, patch: SessionItemPatch) => void;
  canonicalPatch: (match: SessionItemMatch, patch: SessionItemPatch) => void;
  removeItems: (match: SessionItemMatch) => void;
};
