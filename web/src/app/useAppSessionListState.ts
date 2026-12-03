import { useCallback, useMemo, useRef, useState } from "react";
import { useAppSessionPins } from "./useAppSessionPins";
import type { MultiProjectSessionGroup, SessionItem } from "./appSession";
import {
  sessionListItemKey,
  writeCanonicalPatch,
  writeClearPage,
  writeMergeIncoming,
  writeMergePage,
  writePatchItems,
  writeRemoveItems,
  writeReplacePage,
  writeReplacePageKeepContext,
  type SessionListWrites,
} from "./appSessionWrites";

/** 会话列表、跨项目 pending 和归档面板的状态集合。 */
export function useAppSessionListState() {
  const [sessions, setSessions] = useState<SessionItem[]>([]);
  const sessionsRef = useRef<SessionItem[]>([]);
  // 下游签名依赖字面量类型，不能拓宽为 boolean / number。
  const multiProjectSessionsEnabled: true = true;
  // session.created 的多项目重拉在 300ms 窗口内合并。
  const MULTI_PROJECT_RELOAD_DEBOUNCE_MS: 300 = 300;
  const [multiProjectSessionGroups, setMultiProjectSessionGroups] = useState<MultiProjectSessionGroup[]>([]);
  const multiProjectSessionGroupsRef = useRef<MultiProjectSessionGroup[]>([]);
  const [multiProjectSessionsLoading, setMultiProjectSessionsLoading] = useState(false);
  const multiProjectLoadSeqRef = useRef(0);
  const [multiProjectPendingByKey, setMultiProjectPendingByKey] = useState<Record<string, boolean>>({});
  const multiProjectPendingRef = useRef<Record<string, boolean>>({});
  const [multiProjectAwaitingByKey, setMultiProjectAwaitingByKey] = useState<Record<string, boolean>>({});
  const multiProjectAwaitingRef = useRef<Record<string, boolean>>({});
  const { applyPinSnapshot } = useAppSessionPins();
  // 置顶快照每变一次都会换函数身份，但写入口的成员身份必须稳定：
  // 原先下游 useCallback 的依赖里放的是 `setSessions`（稳定），换成快照函数会让
  // 一批回调在每次置顶变化时重建。所以快照走 ref，写入语义保持恒定。
  const applyPinSnapshotRef = useRef(applyPinSnapshot);
  applyPinSnapshotRef.current = applyPinSnapshot;
  const applyPins = useCallback(
    (items: SessionItem[], rootId: string) => applyPinSnapshotRef.current(items, rootId),
    [],
  );
  const sessionWrites = useMemo<SessionListWrites>(() => ({
    mergeIncoming: (incoming) => setSessions((prev) => writeMergeIncoming(prev, incoming)),
    replacePage: (incoming, rootId) => setSessions(() => writeReplacePage(incoming, applyPins, rootId)),
    mergePage: (incoming, rootId) => setSessions((prev) => writeMergePage(prev, incoming, applyPins, rootId)),
    replacePageKeepContext: (incoming, rootId) => setSessions((prev) => writeReplacePageKeepContext(prev, incoming, applyPins, rootId)),
    clearPage: () => setSessions(() => writeClearPage()),
    patchItems: (match, patch) => setSessions((prev) => writePatchItems(prev, match, patch)),
    canonicalPatch: (match, patch) => setSessions((prev) => writeCanonicalPatch(prev, match, patch)),
    removeItems: (match) => setSessions((prev) => writeRemoveItems(prev, match)),
  }), [applyPins]);
  const [syncingSessionKeys, setSyncingSessionKeys] = useState<Set<string>>(() => new Set());
  const [archivedGroups, setArchivedGroups] = useState<MultiProjectSessionGroup[]>([]);
  const [archiveOpen, setArchiveOpen] = useState(false);
  const [archiveLoading, setArchiveLoading] = useState(false);
  const [archiveReloadToken, setArchiveReloadToken] = useState(0);
  const [hasMoreSessions, setHasMoreSessions] = useState(false);
  const [loadingOlderSessions, setLoadingOlderSessions] = useState(false);
  const [sessionListMode, setSessionListMode] = useState<"local" | "import">("local");

  return {
    sessions, sessionWrites, sessionsRef, multiProjectSessionsEnabled, MULTI_PROJECT_RELOAD_DEBOUNCE_MS,
    multiProjectSessionGroups, setMultiProjectSessionGroups, multiProjectSessionGroupsRef,
    multiProjectSessionsLoading, setMultiProjectSessionsLoading, multiProjectLoadSeqRef,
    multiProjectPendingByKey, setMultiProjectPendingByKey, multiProjectPendingRef, applyPinSnapshot,
    multiProjectAwaitingByKey, setMultiProjectAwaitingByKey, multiProjectAwaitingRef,
    syncingSessionKeys, setSyncingSessionKeys, archivedGroups, setArchivedGroups, archiveOpen,
    setArchiveOpen, archiveLoading, setArchiveLoading, archiveReloadToken, setArchiveReloadToken,
    hasMoreSessions, setHasMoreSessions, loadingOlderSessions, setLoadingOlderSessions,
    sessionListMode, setSessionListMode,
  };
}
