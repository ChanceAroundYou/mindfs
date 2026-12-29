import assert from "node:assert/strict";
import { closeSync, openSync, readFileSync } from "./source-map-fs.mjs";
import { resolve } from "node:path";
import { test } from "vitest";

test("session-viewer-scroll-split", async () => {
const root = new URL("../", import.meta.url);
const readPhysical = (path) => {
  const fd = openSync(resolve(root.pathname, path), "r");
  try { return readFileSync(fd, "utf8"); } finally { closeSync(fd); }
};
const viewer = readPhysical("src/components/session/SessionViewer.tsx");
const scroll = readPhysical("src/components/session/useSessionViewerScroll.ts");
const windowing = readPhysical("src/components/session/useSessionWindowing.ts");
const timelineView = readPhysical("src/components/session/SessionViewerTimeline.tsx");
const meta = readPhysical("src/components/session/buildTimelineItemMeta.ts");
const styles = readPhysical("src/components/session/sessionViewerStyles.ts");
const loadingState = readPhysical("src/components/session/SessionViewerLoadingState.tsx");
const sharedScroll = readPhysical("src/components/common/scrollToBottom.ts");

assert.ok(viewer.split("\n").length - 1 < 500, "the physical viewer stays below the hard line");
assert.match(viewer, /useSessionViewerScrollState\(activeScrollRef\)/);
assert.match(viewer, /useSessionViewerScrollPositionEffects\(/);
assert.match(viewer, /useSessionViewerStickinessEffect\(/);
assert.match(viewer, /useTargetSeqScroll\([\s\S]*?targetSeqScrollKeyRef[\s\S]*?cancelTargetSeqScroll/);
assert.match(scroll, /STICK_REARM_PX/);
assert.match(scroll, /movedUp/);
assert.match(scroll, /refreshCurrentUserMessageIndex\(\)/);
assert.match(meta, /for \(let i = 0; i < timeline\.length; i \+= 1\)/);
assert.match(viewer, /<style>\{sessionViewerAnimationStyles\}<\/style>/);
assert.match(styles, /@keyframes sessionLoadingPulse/);

// ── 2026-10-27 回归：按钮显隐与 scroll 监听 ───────────────────────────
// 事故：b24dbee3 加手势监听时把 addEventListener("scroll") 删了但 removeEventListener 留着，
// 于是按钮只能由「只会置真」的三个手势点亮，滚轮下到底不消失、拖滚动条上滑不出现。
assert.match(
  scroll,
  /el\.addEventListener\("scroll", updateStickiness/,
  "scroll 监听必须存在：它是按钮显隐的唯一输入",
);
assert.match(scroll, /el\.removeEventListener\("scroll", updateStickiness\)/);
assert.match(
  scroll,
  /const bottomDistance = distanceFromBottom\(el\);[\s\S]*setShowJumpToLatest\(bottomDistance > STICK_REARM_PX\)/,
  "按钮显隐必须由实际离底距离决定，不能与 shouldStickToBottomRef 混用",
);
// 手势只让位，不再各自点亮按钮（否则又变成多真相源）。
{
  const gestureBlock = scroll.slice(scroll.indexOf("const onWheel"));
  assert.doesNotMatch(
    gestureBlock,
    /setShowJumpToLatest\(true\)/,
    "手势不应直接置按钮可见：显隐只由位置读数决定",
  );
}

// ── 2026-10-27 回归：到底按钮逐帧收敛 ─────────────────────────────────
// 一次 smooth 会被虚拟库的即时 scrollTop 写入打断，停在半路。
// 收敛算法已抽到 components/common/scrollToBottom.ts，会话与任务详情共用；
// 这里钉住「会话仍走同一份实现」，而那份实现本身必须逐帧收敛且有帧数上限。
assert.match(scroll, /convergeScrollToBottom\(container/, "会话到底必须复用共享收敛");
assert.match(sharedScroll, /requestAnimationFrame\(step\)/, "到底必须逐帧收敛");
assert.match(sharedScroll, /SCROLL_CONVERGE_MAX_FRAMES/, "收敛必须有帧数上限");

// ── 2026-10-27 回归：前插按元素矩形锚定 ───────────────────────────────
// 虚拟化下 scrollHeight 是估算高度，前插后测量修正不会在后退方向补偿，
// 所以只能用「同一行元素的真实矩形」当锚，多帧收敛。
assert.match(timelineView, /data-timeline-key=\{String\(row\.key\)\}/, "虚拟行必须携带稳定的锚定键");
assert.match(windowing, /querySelectorAll<HTMLElement>\("\[data-timeline-key\]"\)/, "loadMore 必须找视口内锚点行");
assert.match(windowing, /getBoundingClientRect\(\)\.top - anchorTop/, "前插必须按真实矩形回补");

// ── 2026-10-28 回归：锚点的**时间基准**必须在回包那一刻 ────────────────
// 事故：锚点在发请求之前采样（`containerTop` / `anchorTop` / `scrollHeight - scrollTop`）。
// 提前量改成一整屏之后，请求总在用户还在上滚的时候发出去；飞行几百毫秒里他滚掉的 S 被
// `settleStep` 的 `row.top - anchorTop` 一起算进 delta，回补写完视口整体跳 S ——
// 这就是「加载完成后还是闪一下」。真机实测 15 行同帧整齐上移 480px（= 4 个滚轮格，
// 正好等于飞行期间的上滚量），scrollTop 比 scrollHeight 多涨 120px。
// 夹具 ⑦ 用「回包那一刻的锚行」做判据：旧写法 -240px 失败，新写法 0 通过。
{
  assert.match(
    windowing,
    /const captureAnchor = \(\) => \{/,
    "锚点必须收进一个函数里，采样时机才可能被调整（也才可能被断言）",
  );
  const beforeRequest = windowing.slice(0, windowing.indexOf("getSessionWindow(rootId"));
  assert.doesNotMatch(
    beforeRequest,
    /anchorTop = top/,
    "锚点不能在发请求之前采样：飞行期间用户还在滚，那段距离会被算进回补",
  );
  const afterResponse = windowing.slice(windowing.indexOf("getSessionWindow(rootId"));
  assert.match(
    afterResponse,
    /captureAnchor\(\);/,
    "回包之后、提交之前必须重新采一次锚点（用飞行结束时的参照系）",
  );
  assert.ok(
    afterResponse.indexOf("captureAnchor();") < afterResponse.indexOf("flushSync(() => {"),
    "锚点必须在 flushSync 提交**之前**采：提交之后新行已经在 DOM 里，参照系又变了",
  );
}

// ── 2026-10-28 回归：回补循环遇上用户上滚必须让位，且参照系不能用内容坐标 ──────
// 事故（真机 3/5 次）：回补循环用屏幕 y，而屏幕 y 同时被「布局变了」和「用户滚了」改动，
// 读数分不开 —— 用户滚 120px 被当成「还没补够」，一路补回去，屏幕上整块上行一个滚轮格。
//
// 试过的错解：换成内容坐标（`rect.top - 容器顶 + scrollTop`）。它对滚动不变，看着更干净，
// 但会把**虚拟器自己写的 scrollTop 补偿**也抵消掉 —— 库在前进方向已经补过一笔，内容坐标
// 读到的还是全额，我们再补一次。夹具实测库写 4480→4698，我们又 +218，六页每页漂 218px。
// 屏幕 y 天然吸收库的补偿，只需要单独认出“这一帧是用户滚的”：
// 库只会往**大**了写（后退方向被 G-KD 整个关掉），所以 scrollTop 变小只可能来自手势。
{
  const settleBlock = windowing.slice(windowing.indexOf("const settleStep = () =>"));
  assert.doesNotMatch(
    windowing,
    /contentTopOf/,
    "参照系不能用内容坐标：它把虚拟器自己的 scrollTop 补偿也抵消掉，回补会双计（夹具漂 218px）",
  );
  assert.match(
    settleBlock,
    /const delta = row\s*\n?\s*\? row\.getBoundingClientRect\(\)\.top - anchorTop/,
    "锚行在时必须按**屏幕 y** 回补（内容坐标会双计）",
  );
  assert.match(
    settleBlock,
    /if \(el\.scrollTop - lastScrollTop < -SETTLE_PX\) \{/,
    "用户上滚（scrollTop 变小）时必须认出这一帧，不能让回补把他的手势抵消掉",
  );
  assert.ok(
    settleBlock.indexOf("el.scrollTop - lastScrollTop") < settleBlock.indexOf("el.scrollTop += delta"),
    "让位判断必须排在写 scrollTop 之前",
  );
  const rebaseline = settleBlock.slice(
    settleBlock.indexOf("el.scrollTop - lastScrollTop < -SETTLE_PX"),
    settleBlock.indexOf("el.scrollTop += delta"),
  );
  assert.doesNotMatch(
    rebaseline,
    /el\.scrollTop\s*(\+=|-=|=)/,
    "让位分支一个字节都不能写：写回去就等于把他滚掉的距离补回来",
  );
  assert.match(rebaseline, /anchorTop = row\.getBoundingClientRect\(\)\.top/, "让位时参照系必须跟着挪");
}

// ── 2026-10-27 回归：一次上滑只翻一页（失控连翻到底）─────────────────
// 事故：锚行有 key 但前插后被推出 overscan 永不挂载时，旧代码「有 anchorKey 走矩形、
// 无 anchorKey 走 scrollHeight」两条分支都不成立，一个字节都不写 → scrollTop 停在 0 →
// 顶部哨兵持续 intersecting → 每重建一次 observer 就点着下一页（实测一次手势连发 29 次
// 请求、冲完 240 条并停在顶部）。
assert.match(
  windowing,
  /isPrependingRef\.current \|\|[\s\S]{0,80}!armedRef\.current/,
  "loadMore 必须在上一页回补期间、以及「用户还没再往上滚」时都拒收新请求",
);
// 提前量提到半屏以后，回补完成时哨兵往往仍落在提前量之内，只靠 isPrependingRef 挡不住
// 页与页之间的间隙。必须有「收工上闸 → 再滚才重新武装」这一对。
assert.match(windowing, /armedRef\.current = false/, "前插收工必须上闸");
assert.match(windowing, /armedRef\.current = true/, "用户再往上滚必须能重新武装");
assert.match(windowing, /PREPEND_REARM_PX/, "重新武装需要位移阈值，否则一次轻微抖动就放行");
// 重新武装必须**重建 observer**：哨兵回补后一直停在提前量之内，intersection 没有变化，
// IO 不会再投递一次 —— 只把 ref 置真，上一页结束后再也点不动（实测：置于 259px 处再滚
// 也不加载）。判据是「epoch 进 observer effect 的依赖」+「重新武装时推进 epoch」。
{
  const observerEffect = windowing.slice(windowing.indexOf("new IntersectionObserver"));
  assert.match(
    observerEffect,
    /\}, \[windowMeta\.hasMore, loadMore, armEpoch\]\)/,
    "重新武装必须让哨兵 effect 重建 observer，否则 IO 不再投递",
  );
  const rearmBlock = windowing.slice(windowing.indexOf("const onScroll = () => {"));
  assert.match(rearmBlock, /setArmEpoch\(/, "重新武装时必须推进 epoch 以重建 observer");
}
{
  // 锚行未挂载时必须退回 scrollHeight 差值，不能「有 key 就只走矩形」。
  const settleBlock = windowing.slice(windowing.indexOf("const settleStep = () =>"));
  assert.match(
    settleBlock,
    /const delta = row\s*\n?\s*\? /,
    "锚行在不在都要算得出 delta：缺失时必须退回 scrollHeight 差值",
  );
  assert.doesNotMatch(
    settleBlock,
    /else if \(frames < 2\)/,
    "锚行缺失不能只重试两帧就放弃（那时它还没挂载回来）",
  );
  assert.doesNotMatch(
    settleBlock,
    /if \(!anchorKey\) \{\s*\n\s*el\.scrollTop = el\.scrollHeight - anchor/,
    "scrollHeight 回补不能只在没有 anchorKey 时才走",
  );
}

// ── 2026-10-27 回归：补偿必须在**绘制之前**发生（闪一下的来源）─────────
// 事故：`setVisibleExchanges(...)` 之后直接 `requestAnimationFrame(settle)`。React 把这几个
// setState 排到下一帧，而 rAF 回调完全可以排在提交**之前** —— 那一帧读到旧 DOM，delta 为 0、
// 回补落空；新行则在下一帧一次性推上来，用户看到「闪一下 + 位置抖一下」。
// 修法：状态提交用 flushSync 同步落地，紧接着同步跑第一步回补，之后才交回 rAF 吸收测量修正。
assert.match(windowing, /import \{ flushSync \} from "react-dom"/, "前插提交必须用 flushSync 同步落地");
assert.match(
  windowing,
  /flushSync\(\(\) => \{\s*\n\s*setVisibleExchanges/,
  "flushSync 必须包住整批前插状态（只包一半仍会跨帧）",
);
{
  // 第一次回补必须是同步调用，不能又塞回 rAF。
  const afterCommit = windowing.slice(windowing.indexOf("flushSync(() => {"));
  assert.match(
    afterCommit,
    /if \(!settleStep\(\)\)/,
    "提交之后必须立刻同步跑一次回补（绘制之前），不能只排 rAF",
  );
  assert.ok(
    afterCommit.indexOf("if (!settleStep())") < afterCommit.indexOf("window.requestAnimationFrame(settle)"),
    "同步回补必须排在 rAF 收敛之前",
  );
  // ── 2026-10-27 回归：全屏闪烁（空视口被画出去）──────────────────────
  // 事故：flushSync 提交时时间线已经是「新页 + 旧页」，但虚拟器的 offset 还停在前插前的
  // scrollTop —— 它只由 scroll 事件驱动，而 scroll 事件要等浏览器渲染步骤才派发。于是这次
  // 提交按旧 offset 去 map 新数组：视口区间落在**刚插进来的最老一段**（实测 p-177-* 33 行
  // 全部在视口上方，覆盖率 0%），直到下一个 scroll 事件才换回原处。CPU 降速 12× 复现：
  // 两次提交同在 frame 170、相隔 608 ms，中间那 0% 覆盖被单独画了一帧。
  // 修法：同步回补写完 scrollTop 之后主动 dispatch 一次 scroll，让库在**同一任务内**重算
  // 区间并 flushSync 重渲染，中间态一次都不呈现（复测：scroll 写在前、commit 在后、pct=100）。
  assert.match(
    afterCommit,
    /container\.dispatchEvent\(new Event\("scroll"\)\)/,
    "同步回补之后必须主动派发 scroll，否则虚拟器仍按旧 offset 渲染出一帧空视口",
  );
  assert.ok(
    afterCommit.indexOf("if (!settleStep())") < afterCommit.indexOf('dispatchEvent(new Event("scroll"))'),
    "合成 scroll 必须在第一次同步回补（写 scrollTop）之后，否则虚拟器读到的还是旧 offset",
  );
}

// ── 2026-10-27 回归：上翻转圈不能占布局 ────────────────────────────────
// 事故：转圈是内容流里 padding 8px + 14px 的块，出现时把所有内容下推 ~30px、消失时推回来，
// 与前插回补叠加就是「加载时闪一下、位置晃一下」。改成 height:0 的 sticky 浮层：
// 视觉上贴视口顶，盒模型高度为零，出现/消失都不动任何行。
{
  const spinnerBlock = loadingState.slice(loadingState.indexOf("loadingMore ? ("));
  assert.match(spinnerBlock, /position: "sticky"/, "上翻转圈必须是浮层");
  assert.match(spinnerBlock, /height: 0/, "上翻转圈必须不占布局高度");
  assert.doesNotMatch(spinnerBlock, /padding: "8px 0"/, "转圈不能再用 padding 撑开文档流");
}

// ── 2026-10-27 回归：窗口态必须按会话重建 ─────────────────────────────
// 事故：windowMeta 跨会话残留，`applyWindow(keepOlder)` 取 `min(旧 minSeq, 新 minSeq)`，
// 从 seq 起于 1 的会话切到起于 233 的会话后 minSeq 被钉在 1，`loadMore` 恒发
// `beforeSeq=1` → 服务端回空 → `res` 为 null 直接返回 → **上翻一页也加载不出来**。
// 顺序也有要求：必须在发出尾部窗口请求之前重置，否则 keepOlder 先吃到旧值。
{
  const resetAt = windowing.indexOf("setWindowMeta({ total: 0, hasMore: false, minSeq: 0, maxSeq: 0 });");
  const initAt = windowing.indexOf('getSessionWindow(rootId || "", sessionKey, { latest: SESSION_WINDOW_SIZE');
  assert.ok(resetAt > 0, "切换会话时必须重置 windowMeta");
  assert.ok(initAt > 0, "初始化窗口拉取必须存在");
  assert.ok(resetAt < initAt, "windowMeta 必须在拉取尾部窗口之前重置");
}

// ── 2026-11-30 回归：绝对顶部重新武装死锁（快滚打断 settle）────────────
// 实测：900ms 快滚到第 8 步 scrollTop=0 后再无可请求的窗口；哨兵仍 hit:true，
// IO 总数冻结；wheel 与下滚回顶都不恢复。根因是重新武装锚点在 settle 收工时写成
// 当前 scrollTop，触顶后为 0，而条件要求再上滚 24px，永假。
{
  const loadFetchAt = windowing.indexOf("beforeSeq: windowMeta.minSeq");
  const loadMoreAt = windowing.indexOf("const loadMore = useCallback");
  const armAt = windowing.indexOf("armWatchRef.current = { key: sessionKey, top:", loadMoreAt);
  assert.ok(loadFetchAt > 0 && armAt > loadMoreAt && armAt < loadFetchAt, "重新武装锚点必须在发请求前捕获");
  const beforeFetch = windowing.slice(armAt, loadFetchAt);
  assert.match(
    beforeFetch,
    /armWatchRef\.current = \{ key: sessionKey, top: container\?\.scrollTop \?\? 0 \}/,
    "锚点取发请求时的 scrollTop，不能被 settle 打断后改写成 0",
  );
  // settle 的视口锚必须在回包那一刻取（历史约束），不能为了修闸门把它提前。
  const captureAt = windowing.indexOf("captureAnchor();");
  assert.ok(captureAt > loadFetchAt, "settle 锚点仍必须在回包后采样");
  const gateAt = windowing.indexOf("armedRef.current = false;");
  assert.ok(gateAt > 0, "前插收工仍必须上闸");
  const gateTail = windowing.slice(gateAt, gateAt + 320);
  assert.doesNotMatch(
    gateTail,
    /armWatchRef\.current\s*=/,
    "收工不能再覆盖锚点：下一页还没滚就触顶时，旧值会把闸门永久关死",
  );
}

// 顶部边界：已经在 scrollTop=0 时，位移条件不可能满足；必须认用户意图。
{
  const intentAt = windowing.indexOf("const onIntent =");
  assert.ok(intentAt > 0, "必须有顶部意图入口");
  const intentBlock = windowing.slice(intentAt, windowing.indexOf("const onScroll =", intentAt));
  assert.match(intentBlock, /root\.scrollTop\s*<=\s*PREPEND_REARM_PX/, "意图入口只在顶部生效");
  assert.match(intentBlock, /deltaY\s*<\s*0/, "wheel 只认向上滚");
  assert.match(intentBlock, /PageUp/, "键盘向上翻页也要能重新武装");
  assert.match(intentBlock, /topIntentConsumedRef\.current\s*=\s*true/, "一次意图只能消费一次");
  assert.match(intentBlock, /setArmEpoch\(/, "顶部意图必须重建 observer，不能只改 ref");
  assert.match(windowing, /root\.scrollTop\s*>\s*PREPEND_REARM_PX[\s\S]{0,140}topIntentConsumedRef\.current\s*=\s*false/, "离开顶部后必须复位消费标记");
  for (const type of ["wheel", "touchmove", "keydown"]) {
    assert.match(windowing, new RegExp(`addEventListener\\(\\s*"${type}", onIntent`), `${type} 必须接到意图入口`);
    assert.match(windowing, new RegExp(`removeEventListener\\(\\s*"${type}", onIntent`), `${type} 必须在清理时摘掉`);
  }
}

console.log("session-viewer-scroll-split.test.mjs: OK");
});
