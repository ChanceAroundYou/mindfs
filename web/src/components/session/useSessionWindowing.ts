import type { SessionServiceEvent } from "../../shared/sessionTypes";
import { coveredTailReset } from "../../services/session/sessionWindowFetch";
import { getRootNodeId } from "../../services/net/rootNode";
import { useCallback, useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";
import type { Dispatch, MutableRefObject, RefObject, SetStateAction } from "react";
import {
  OPEN_SESSION_WINDOW_REUSE_MS,
  SESSION_WINDOW_SIZE,
  clearWindowedView,
  getSessionWindow,
  isPersistedSeq,
  mergeSessionExchanges,
  setWindowedView,
  type ExchangeAux,
  type SessionBlock,
  type SessionWindowMeta,
} from "../../services/session";
import { combineWindowBlocks } from "../../services/session/sessionSteerResult";
import { subscribeSessionWindowRefresh } from "../../services/session/sessionWindowRefresh";
import { useSessionTailRefresh } from "./useSessionTailRefresh";
import type { ExchangeArray, SessionItem } from "./sessionViewerTypes";
/**
 * 顶部预取的提前量：哨兵距视口顶不足「视口高度 × 这个比例」就请求上一页。
 *
 * 提前量必须按**真实视口高度**算，不能写死像素 —— 手机与桌面的可视高度差一倍以上，
 * 写死值必然在其中一端要么太晚要么刚进页面就触发。这一屏也是 `armedRef` 的容量依据：
 * 一页通常不止一屏，所以一次手势仍然只翻一页。
 */
const LOAD_MORE_AHEAD_RATIO = 1;
const PREPEND_REARM_PX = 24;
export type SessionWindowingCtx = {
  navigating: MutableRefObject<boolean>;
  session: SessionItem | null;
  sessionKey: string | null;
  sessionNodeId: string | undefined;
  rootId?: string | null;
  windowMeta: SessionWindowMeta;
  loadingMore: boolean;
  applyWindow: (
    res: { session: any; meta: SessionWindowMeta } | null,
    opts?: { keepOlder?: boolean },
  ) => boolean | void;
  mergeSteerBlocks: (incoming: Record<string, SessionBlock[]>, rows: ExchangeArray, previous: Record<string, SessionBlock[]>) => Record<string, SessionBlock[]>;
  setVisibleExchanges: Dispatch<SetStateAction<ExchangeArray>>;
  setVisibleAux: Dispatch<SetStateAction<Record<string, ExchangeAux[]>>>;
  setVisibleBlocks: Dispatch<SetStateAction<Record<string, SessionBlock[]>>>;
  setWindowMeta: Dispatch<SetStateAction<SessionWindowMeta>>;
  setLoadingMore: Dispatch<SetStateAction<boolean>>;
  setShowJumpToLatest: Dispatch<SetStateAction<boolean>>;
  shouldStickToBottomRef: MutableRefObject<boolean>;
  isPrependingRef: MutableRefObject<boolean>;
  activeScrollRef: RefObject<HTMLDivElement | null>;
  scrollRef: RefObject<HTMLDivElement | null>;
  topSentinelRef: RefObject<HTMLDivElement | null>;
  stickSessionToBottom: (behavior?: ScrollBehavior) => void;
};
/**
 * 会话窗口化的三件事，共用同一份 `visibleExchanges / visibleAux / windowMeta`：
 *   ① 切换会话时拉尾部窗口当首帧，并把可见行置底；
 *   ② 顶部哨兵进入视口就上翻一页（前插合并 + rAF 回补滚动位置）；
 *   ③ 首帧种子里只留**已落盘**的行。
 *
 * 从 SessionViewer 抽出（2026-10-08）。`applyWindow` 仍留在宿主 —— 方案 C 的重锚定
 * effect 也要用它，那条路径与窗口分页无关，搬进来会把两件事混在一起。
 */
export function useSessionWindowing(ctx: SessionWindowingCtx) {
  const {
    session,
    sessionKey,
    sessionNodeId,
    rootId,
    windowMeta,
    loadingMore,
    applyWindow, mergeSteerBlocks,
    setVisibleExchanges,
    setVisibleAux,
    setVisibleBlocks,
    setWindowMeta,
    setLoadingMore,
    setShowJumpToLatest,
    shouldStickToBottomRef,
    isPrependingRef,
    activeScrollRef,
    scrollRef,
    topSentinelRef,
    stickSessionToBottom,
  } = ctx;
  const armedRef = useRef(true);
  const [armEpoch, setArmEpoch] = useState(0);
  const [refreshToken, setRefreshToken] = useState(0);
  const tail = useRef<Awaited<ReturnType<typeof getSessionWindow>>>(null);
  const reading = useRef(false);
  const identity = `${String(sessionNodeId || "")}|${String(rootId || "")}|${sessionKey}`;
  const [readyIdentity, setReadyIdentity] = useState<string | null>(() => sessionKey ? null : identity);
  const ready = readyIdentity === identity;
  const reconnectRead = useRef<SessionServiceEvent | undefined>(undefined);
  const reconnectReset = useRef<Record<string, unknown> | undefined>(undefined);
  useSessionTailRefresh({
    rootId: rootId || "", nodeId: sessionNodeId, tail, reading,
    sessionKey,
    shouldStickToBottomRef,
    isPrependingRef,
    setRefreshToken, reconnectRead, reconnectReset,
  });
  const initIdentityRef = useRef("");
  const lastRefreshTokenRef = useRef(refreshToken);
  // Keep scroll intent without rebuilding the sentinel observer.
  const armWatchRef = useRef<{ key: string | null; top: number }>({ key: null, top: 0 });
  // CUSTOM(G-TF): At the top, consume one wheel/touch/key intent per visit.
  const topIntentConsumedRef = useRef(false);
  // 初始化：会话切换时拉取尾部窗口，复位置底；拉取失败回退到 props 传入的全量/窗口。
  useEffect(() => {
    let cancelled = false;
    // 刷新（refreshToken 变化）时不要无条件拉回底部：用户可能正停在历史里。
    // 只有首次挂载/切换会话（reseed）或原本就跟随底部时才继续跟随。
    const wasStuck = shouldStickToBottomRef.current;
    const reseed = initIdentityRef.current !== identity;
    initIdentityRef.current = identity;
    if (reseed) setReadyIdentity(null);
    const isRefresh = !reseed && refreshToken !== lastRefreshTokenRef.current;
    lastRefreshTokenRef.current = refreshToken;
    setLoadingMore(false);
    // 切会话重置闸门：新会话的首屏还没铺满，哨兵本来就在视口里，这时必须允许加载。
    armedRef.current = true;
    armWatchRef.current = { key: sessionKey, top: 0 };
    topIntentConsumedRef.current = false;
    if (!sessionKey) {
      setReadyIdentity(identity);
      setVisibleExchanges([]);
      setVisibleAux({});
      setVisibleBlocks({});
      setWindowMeta({ total: 0, hasMore: false, minSeq: 0, maxSeq: 0 });
      return;
    }
    // Seed only the persisted rows already bounded by the cache budget.
    setWindowedView(sessionKey, true);
    if (reseed) {
      tail.current = null;
      const incomingExs = Array.isArray(session?.exchanges) ? (session.exchanges as ExchangeArray) : ([] as ExchangeArray);
      const seedExs = incomingExs.filter((e) => isPersistedSeq((e as any)?.seq));
      const seedAux: Record<string, ExchangeAux[]> = {};
      const seedSeqs = new Set(seedExs.map((e) => Number((e as any)?.seq || 0)));
      for (const [k, v] of Object.entries((session?.exchange_aux || {}) as Record<string, ExchangeAux[]>)) {
        if (seedSeqs.has(Number(k))) seedAux[k] = v;
      }
      const seedBlocks: Record<string, SessionBlock[]> = {};
      for (const [k, v] of Object.entries(
        (session?.blocks || {}) as Record<string, SessionBlock[]>,
      )) {
        if (seedSeqs.has(Number(k))) seedBlocks[k] = v;
      }
      setVisibleExchanges(seedExs);
      setVisibleAux(seedAux);
      setVisibleBlocks(mergeSteerBlocks(seedBlocks, seedExs, {}));
      // Reset the pagination cursor when changing sessions.
      setWindowMeta({ total: 0, hasMore: false, minSeq: 0, maxSeq: 0 });
    }
    reading.current = true;
    const reconnect = isRefresh ? reconnectRead.current : undefined;
    const read = (event?: SessionServiceEvent) => getSessionWindow(rootId || "", sessionKey, { latest: SESSION_WINDOW_SIZE,
      reconnect: event,
      nodeId: sessionNodeId,
      openReader: isRefresh ? undefined : "viewer",
      reuseWithinMs: isRefresh ? 0 : OPEN_SESSION_WINDOW_REUSE_MS,
    });
    void read(reconnect)
      .then(async (res) => {
        if (!reconnect || cancelled || reconnectRead.current !== reconnect) return res;
        reconnectRead.current = undefined;
        const reset = reconnectReset.current;
        reconnectReset.current = undefined;
        if (res && (!reset || !reset.turn_id ||
            coveredTailReset(reset, rootId || "", sessionNodeId || getRootNodeId(rootId || ""), res))) return res;
        return read();
      })
      .then((res) => {
        if (cancelled) return;
        // Preserve previously loaded rows while applying the latest window.
        tail.current = res;
        applyWindow(res, { keepOlder: true });
        if (res) {
          if (shouldStickToBottomRef.current && (reseed || wasStuck)) {
            setShowJumpToLatest(false);
            window.requestAnimationFrame(() => { if (!cancelled && shouldStickToBottomRef.current) stickSessionToBottom("auto"); });
          }
        }
      })
      .catch(() => {})
      .finally(() => { if (!cancelled) { reading.current = false; setReadyIdentity(identity); } });
    return () => {
      cancelled = true;
      reading.current = false;
      clearWindowedView(sessionKey);
    };
  }, [sessionKey, sessionNodeId, rootId, applyWindow, refreshToken]);
  // 手动同步成功后重拉尾部窗口。事件带 (rootId, sessionKey) 双键，避免同名会话
  // 在另一项目同步时把当前视图刷掉；订阅随组件卸载一起撤销。
  useEffect(() => {
    if (!sessionKey) return;
    const unsubscribe = subscribeSessionWindowRefresh((event) => {
      if (event.rootId === rootId && event.sessionKey === sessionKey && (!event.nodeId || event.nodeId === sessionNodeId || (!sessionNodeId && event.nodeId === getRootNodeId(rootId)))) {
        reconnectRead.current = undefined;
        setRefreshToken((value) => value + 1);
      }
    });
    return unsubscribe;
  }, [sessionKey, rootId, sessionNodeId]);
  // 向上翻页：锚定视口内第一条可见行，请求 beforeSeq=minSeq 的历史段，
  // 函数式前置合并后在若干帧里按**真实矩形**回补滚动位置。
  const loadMore = useCallback(() => {
    const container = activeScrollRef?.current;
    // isPrependingRef：上一页还在回补位置时不接新请求。否则哨兵（scrollTop 尚未恢复时
    // 仍停在视口里）会把下一页连着点着，一次上滑把历史全部加载完（2026-10-27 真机）。
    // armedRef：每次前插之后必须**再滚一次**才重新武装。触发点提前到一屏以后，哨兵在
    // 回补完成后可能仍落在提前量之内（短页更是如此），IO 每次重建都会立刻回调 ——
    // 只靠 isPrependingRef 挡不住「page 之间的间隙」，一次手势又会连翻好几页。
    if (
      !container || ctx.navigating.current ||
      loadingMore ||
      isPrependingRef.current ||
      !armedRef.current ||
      !windowMeta.hasMore ||
      !sessionKey
    ) {
      return;
    }
    // G-KB 回归修复（2026-10-27）：以前只记 `scrollHeight - scrollTop` 并在一个 rAF 里
    // 写一次。虚拟化路径下这个 scrollHeight 是 estimateSize 撑出来的占位高度，
    // 前插后 overscan 那几行先挂载再实测，每行 estimate→actual 的差值都会让下面所有行
    // 整体位移；而 G-KD 的护栏在后退方向**刻意不补偿**（手势优先），位移就直接落在视口上，
    // 表现为「滚着滚着突然往上跳一大截」。
    // 现在锚定**元素身份 + 屏幕 y**，连续多帧收敛：库补没补、补了多少都被自动吸收，
    // 不会双补偿。
    //
    // 锚点必须在**回包那一刻**采样，不能在发请求时采样（2026-10-28）。
    //
    // 请求飞行几百毫秒，这期间用户往往还在上滚 —— 提前量是一整屏，请求本来就是在他滚的
    // 时候发出去的。若拿发请求时的锚点当参照系，`settleStep` 量到的位移里就混进了他自己
    // 滚掉的那一段 S，于是把 S 一起补偿掉，写完视口整体跳 S：用户看到的「加载完成后还是
    // 闪一下」。真机实测：15 行同帧整齐上移 480px（= 4 个滚轮格，正好是飞行期间的上滚量）。
    // 换成回包那一刻的参照系后，需要补偿的就只剩「新插入内容的高度」。
    let anchorKey = "";
    // 参照系用**屏幕 y**，不是内容坐标。这是踩过两次才定下来的：
    //
    //  - 内容坐标（`rect.top - 容器顶 + scrollTop`）看着更「干净」，但虚拟器自己在前进方向
    //    会写一笔 scrollTop 补偿（`scrollWithAdjustments`，正是为了让行在屏幕上不动），
    //    内容坐标把这一笔又抵消掉 ⇒ 差额仍是全额 ⇒ 我们再补一次。夹具实测：库已写
    //    4480→4698，我们又写 +218，视口整体多滚 218px。屏幕 y 天然吸收库的补偿。
    //  - 屏幕 y 唯一分不开的是**用户自己滚了**，而那有方向：用户上滚只会让行**往上**走
    //    （delta 为负），前插/测量只会让行**往下**走（delta 为正）。见 settleStep。
    //
    // 不能用 offsetTop：虚拟行是绝对定位 + `transform: translateY(...)`，offsetTop 恒 0。
    let anchorTop = 0;
    let anchor = 0;
    const captureAnchor = () => {
      const el = activeScrollRef?.current;
      if (!el) return;
      const boxTop = el.getBoundingClientRect().top;
      for (const row of el.querySelectorAll<HTMLElement>("[data-timeline-key]")) {
        const top = row.getBoundingClientRect().top;
        if (top >= boxTop - 1) {
          anchorKey = row.dataset.timelineKey || "";
          anchorTop = top;
          break;
        }
      }
      anchor = el.scrollHeight - el.scrollTop;
    };
    setLoadingMore(true);
    isPrependingRef.current = true;
    // CUSTOM(G-TF): 闸门锚点必须在发请求时取。settle 可能因为下一次上滚提前收工并把
    // scrollTop 落在 0；若在收工时写锚点，之后就再也无法满足「再上滚 24px」。
    armWatchRef.current = { key: sessionKey, top: container?.scrollTop ?? 0 };
    getSessionWindow(rootId || "", sessionKey, {
        beforeSeq: windowMeta.minSeq,
        limit: SESSION_WINDOW_SIZE,
        nodeId: sessionNodeId,
      })
      .then((res) => {
        if (!res || !container.isConnected || ctx.navigating.current) {
          isPrependingRef.current = false;
          setLoadingMore(false);
          return;
        }
        const winSession = res.session as any;
        const winExchanges = Array.isArray(winSession?.exchanges)
          ? (winSession.exchanges as ExchangeArray)
          : [];
        const winAux =
          (winSession?.exchange_aux as Record<string, ExchangeAux[]>) || {};
        const winBlocks =
          (winSession?.blocks as Record<string, SessionBlock[]>) || {};
        // 状态提交必须同步落地（flushSync），否则「提交」和「回补」会跨帧错位：
        // 平时 React 会把这四个 setState 排到下一帧，而 rAF 回调完全可能插在提交**之前**
        // 跑 —— 那一帧读到的还是旧 DOM，delta 为 0、回补落空；新行则在下一帧一次性推上来，
        // 用户看到的就是「闪一下 + 位置抖一下」（2026-10-27 真机）。
        // flushSync 让新行在本次任务内进入 DOM，紧接着的一次同步回补就发生在**浏览器绘制
        // 之前**，中间没有任何一帧呈现未补偿的状态。
        // 锚点在这一刻才取 —— 见 loadMore 开头 `captureAnchor` 的注释。
        captureAnchor();
        flushSync(() => {
          setVisibleExchanges((prev) => mergeSessionExchanges(winExchanges, prev) as ExchangeArray);
          setVisibleAux((prev) => ({ ...prev, ...winAux }));
          setVisibleBlocks((prev) => mergeSteerBlocks(combineWindowBlocks(prev, winBlocks, winExchanges), winExchanges, prev));
          setWindowMeta(prev => ({ ...res.meta, maxSeq: Math.max(prev.maxSeq, res.meta.maxSeq) }));
          setLoadingMore(false);
        });
        let frames = 0;
        let stableFrames = 0;
        // 帧数上限按「稳定即收工」定：新挂载行的实测（ResizeObserver）与 loading 占位的
        // 消失都可能在若干帧之后才落地，固定跑 N 帧会在测量到达前收工，留下十几像素的残差。
        const MAX_FRAMES = 40;
        const MIN_FRAMES = 4;
        const SETTLE_PX = 1;
        // 收工判据是「连续 3 帧不动」，但新挂载行的测量是**分批**到达的：两批之间可能隔着
        // 好几个安静帧，循环就此收工，下一批实测把视口上方的高度又改了 —— 那时没人再补，
        // 残差直接落在屏幕上（2026-10-28 实测：3 次里有 1 次在收工后 `scrollHeight` 又涨了
        // 699px，`scrollTop` 没跟上，视口内的行整体下移 120px = 一个滚轮格）。
        // 所以「内容高度还在变」也算不稳定，必须继续补到它不动为止。
        let lastHeight = activeScrollRef?.current?.scrollHeight ?? 0;
        // 上一帧收尾时的 scrollTop。用来认出「这一帧的位移是用户滚的」：库只会往**大**了写
        // （`shouldAdjustScrollPositionOnItemSizeChange` 在后退方向被 G-KD 整个关掉），
        // 所以 scrollTop 变小只可能来自手势。
        let lastScrollTop = activeScrollRef?.current?.scrollTop ?? 0;
        // 单步回补：把锚行放回它**在屏幕上的原处**。返回 false 表示容器已不在。
        const settleStep = () => {
          const el = activeScrollRef?.current;
          if (!el) return false;
          if (el.scrollHeight !== lastHeight) {
            lastHeight = el.scrollHeight;
            stableFrames = 0;
          }
          const row = anchorKey
            ? el.querySelector<HTMLElement>(`[data-timeline-key="${CSS.escape(anchorKey)}"]`)
            : null;
          // 用户自己在滚 → **让位**：只把参照系挪到它现在的位置，一个字节都不写。
          // 屏幕 y 分不开「内容变了」和「用户滚了」，但方向分得开（见上）。不回补的话，
          // 他滚多少就被原样滚多少 —— 这正是要的；回补则是把他滚掉的距离又补回去，
          // 屏幕上整块上行一个滚轮格（2026-10-28 实测 3/5 次）。
          if (el.scrollTop - lastScrollTop < -SETTLE_PX) {
            if (row) anchorTop = row.getBoundingClientRect().top;
            anchor = el.scrollHeight - el.scrollTop;
            lastScrollTop = el.scrollTop;
            stableFrames += 1;
            frames += 1;
            return true;
          }
          // 锚行在 → 按它的屏幕 y 回补；锚行没挂载 → 按内容总高度回补。
          //
          // 后者是必须的兜底，不是可选路径（2026-10-27 真机）：真实会话一页 8 条
          // exchange 能展开成 70+ 个时间线条目，前插后原来那行被推到索引 40 开外，
          // 远超视口 + overscan，于是**永远不会再挂载**。此时若不兜底，两条补偿都不走、
          // 一个字节都不写，scrollTop 停在 0 → 顶部哨兵持续 intersecting → 每建一次
          // observer 就点着下一轮 loadMore，一次上滑把整段历史连翻到底（实测 29 次请求
          // 冲完 240 条、停在顶部）。小 fixture 每页只有 16 条、前后都还在挂载，所以
          // 这条路径从来没被测到。
          const delta = row
            ? row.getBoundingClientRect().top - anchorTop
            : el.scrollHeight - anchor - el.scrollTop;
          if (Math.abs(delta) > SETTLE_PX) {
            el.scrollTop += delta;
            // 补完必须**推进参照系**：不推进的话下一帧会量到同一笔差额再补一遍
            // （内容坐标那版实测 +4480 连写两次，视口多滚 218px）。
            if (row) anchorTop = row.getBoundingClientRect().top;
            else anchor = el.scrollHeight - el.scrollTop;
            stableFrames = 0;
          } else {
            stableFrames += 1;
          }
          lastScrollTop = el.scrollTop;
          frames += 1;
          return true;
        };
        // 第一次同步跑（绘制前），之后交回 rAF 继续吸收测量修正。
        if (!settleStep()) {
          isPrependingRef.current = false;
          return;
        }
        // 让虚拟器**在本次任务内**按新的 scrollTop 重算可见区间（2026-10-27 全屏闪烁）。
        //
        // 上面的 flushSync 提交时，时间线已经是「新页 + 旧页」，但虚拟器的 offset 还停在
        // 前插前的 scrollTop —— 它只从 scroll 事件更新，而 scroll 事件要等浏览器渲染步骤才
        // 派发。于是这次提交按旧 offset 去 map 新数组：原来视口那一段被推到很后面，落进
        // 视口区间的是**刚插进来的最老一段**（实测 p-177-*，33 行全在视口上方，视口覆盖率
        // 0%）。等 scroll 事件到了才换成 p-185-*，那一帧空白就此被画出去 —— 用户看到的
        // 「加载完全屏闪一下」。
        // 同步派发一次 scroll 让库自己走它设计好的入口（读 offset → 重算 range → flushSync
        // 重渲染），第二次提交仍在绘制前完成，中间态一次都不呈现。
        container.dispatchEvent(new Event("scroll"));
        const settle = () => {
          if (!container.isConnected || ctx.navigating.current) { isPrependingRef.current = false; return; }
          if (!settleStep()) {
            isPrependingRef.current = false;
            return;
          }
          if ((frames < MIN_FRAMES || stableFrames < 3) && frames < MAX_FRAMES) {
            window.requestAnimationFrame(settle);
            return;
          }
          isPrependingRef.current = false;
          // 收工即上闸：回补后视口停在这里，用户得再往上滚 PREPEND_REARM_PX 才允许下一页。
          // CUSTOM(G-TF): 锚点已在发请求时捕获，收工不再覆盖；否则快滚打断 settle 后
          // 锚点会变成 0，顶部位移条件永假，observer 再也不重建。
          armedRef.current = false;
        };
        window.requestAnimationFrame(settle);
      })
      .catch(() => {
        isPrependingRef.current = false;
        setLoadingMore(false);
      });
  }, [loadingMore, windowMeta, sessionKey, sessionNodeId, rootId]);
  // 顶部哨兵：进入视口（提前量为一整个视口）触发 loadMore，hasMore 耗尽后自动不观察。
  //
  // 提前量从 200px → 半屏 → 一屏：原先要「看见内容不够」才开始加载，观感是滚到顶停一下再补一屏。
  // 提前之后，哨兵在回补完成后通常仍落在提前量之内，所以必须配 `armedRef` —— 每次前插
  // 完成后置假，只有用户再往上滚 PREPEND_REARM_PX 才重新武装，否则 IO 每次重建都会立刻回调。
  useEffect(() => {
    const sentinel = topSentinelRef.current;
    const root = scrollRef.current;
    if (!sentinel || !root || !windowMeta.hasMore) return;
    const observer = new IntersectionObserver(
      (entries) => {
        // 恢复期间排队的相交事件可能在手势接管、离开顶部后才送达。
        if (sentinel.getBoundingClientRect().bottom < root.getBoundingClientRect().top - root.clientHeight * LOAD_MORE_AHEAD_RATIO - 1) return;
        if (entries.some((entry) => entry.isIntersecting) && (!shouldStickToBottomRef.current || root.scrollHeight <= root.clientHeight)) {
          loadMore();
        }
      },
      { root, rootMargin: `${Math.round((root.clientHeight || 0) * LOAD_MORE_AHEAD_RATIO)}px 0px 0px 0px`, threshold: 0 },
    );
    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [windowMeta.hasMore, loadMore, armEpoch]);
  // 前插后需再上滚 PREPEND_REARM_PX 才允许下一次自动加载。
  useEffect(() => {
    const root = scrollRef.current;
    if (!root) return;
    let lastTouchY: number | null = null;
    const onTouchStart = (event: Event) => {
      const touch = (event as TouchEvent).touches[0];
      lastTouchY = touch ? touch.clientY : null;
    };
    const resetTouch = () => { lastTouchY = null; };
    // CUSTOM(G-TF): 触顶后位移条件永假，只能用真实输入意图重新武装。
    const onIntent = (event: Event) => {
      if (armedRef.current || isPrependingRef.current) return;
      const anchor = armWatchRef.current;
      if (anchor.key !== sessionKey) return;
      if (root.scrollTop <= PREPEND_REARM_PX && !topIntentConsumedRef.current) {
        let upward = false;
        if (event.type === "wheel") {
          upward = (event as WheelEvent).deltaY < 0;
        } else if (event.type === "touchmove") {
          const touch = (event as TouchEvent).touches[0];
          upward = !!touch && lastTouchY !== null && touch.clientY > lastTouchY;
          lastTouchY = touch ? touch.clientY : null;
        } else if (event.type === "keydown") {
          upward = ["PageUp", "Home", "ArrowUp"].includes((event as KeyboardEvent).key);
        }
        if (!upward) return;
        topIntentConsumedRef.current = true;
        armedRef.current = true;
        // 与位移重新武装一样必须推进 epoch，否则已 intersecting 的哨兵不会再次投递。
        setArmEpoch((n) => n + 1);
      }
    };
    let previousTop = root.scrollTop;
    const onScroll = () => {
      const from = previousTop;
      previousTop = root.scrollTop;
      if (root.scrollTop > PREPEND_REARM_PX) topIntentConsumedRef.current = false;
      if (armedRef.current) return;
      const anchor = armWatchRef.current;
      if (anchor.key !== sessionKey) return;
      if (!isPrependingRef.current && !ctx.navigating.current && root.scrollTop < Math.max(from, anchor.top) - PREPEND_REARM_PX) {
        armedRef.current = true;
        setArmEpoch((n) => n + 1);
      }
    };
    root.addEventListener("scroll", onScroll, { passive: true });
    root.addEventListener("wheel", onIntent, { passive: true });
    root.addEventListener("touchstart", onTouchStart, { passive: true });
    root.addEventListener("touchmove", onIntent, { passive: true });
    root.addEventListener("touchend", resetTouch, { passive: true });
    root.addEventListener("touchcancel", resetTouch, { passive: true });
    root.addEventListener("keydown", onIntent);
    return () => {
      root.removeEventListener("scroll", onScroll);
      root.removeEventListener("wheel", onIntent);
      root.removeEventListener("touchstart", onTouchStart);
      root.removeEventListener("touchmove", onIntent);
      root.removeEventListener("touchend", resetTouch);
      root.removeEventListener("touchcancel", resetTouch);
      root.removeEventListener("keydown", onIntent);
    };
  }, [sessionKey]);
  return ready;
}
