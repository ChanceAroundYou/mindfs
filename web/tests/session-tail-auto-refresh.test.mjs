import assert from "node:assert/strict";
import { closeSync, openSync, readFileSync } from "./source-map-fs.mjs";
import { resolve } from "node:path";
import { test } from "vitest";

test("session-tail-auto-refresh", () => {
  const root = new URL("../", import.meta.url);
  const read = (relative) => {
    const fd = openSync(resolve(root.pathname, relative), "r");
    try { return readFileSync(fd, "utf8"); } finally { closeSync(fd); }
  };
  const hook = read("src/components/session/useSessionWindowing.ts");
  const source = read("src/components/session/useSessionTailRefresh.ts");

  assert.match(hook, /import \{ useSessionTailRefresh \} from "\.\/useSessionTailRefresh"/);
  const callAt = hook.indexOf("useSessionTailRefresh({");
  assert.ok(callAt > 0, "窗口化 hook 必须启用尾部自动刷新");
  const call = hook.slice(callAt, callAt + 500);
  assert.match(call, /shouldStickToBottomRef/);
  assert.match(call, /isPrependingRef/);
  assert.match(call, /setRefreshToken/);

  assert.match(
    source,
    /import \{ sessionService \} from "\.\.\/\.\.\/services\/session"/,
    "尾部刷新必须复用会话服务派发的实时事件",
  );
  assert.match(
    source,
    /const tailRefreshTimerRef = useRef<number \| null>\(null\)/,
    "自动刷新必须有可清理的去抖定时器",
  );

  const start = source.indexOf("const scheduleTailRefresh = useCallback");
  assert.ok(start > 0, "必须存在尾部刷新调度器");
  const end = source.indexOf("}, [sessionKey, rootId], );", start);
  const block = source.slice(start, end > 0 ? end : start + 2200);
  assert.match(block, /window\.clearTimeout\(tailRefreshTimerRef\.current\)/);
  assert.match(block, /window\.setTimeout\(\(\) => \{/);
  assert.match(
    block,
    /if \(!shouldStickToBottomRef\.current \|\| isPrependingRef\.current\) \{\s*reconnectRead\.current = undefined;\s*reconnectReset\.current = undefined;\s*return;/,
    "用户上翻历史或前插未收工时不许自动补尾部",
  );
  assert.match(block, /setRefreshToken\(\(value\) => value \+ 1\)/);

  const eventStart = source.indexOf("sessionService.dispatcher.subscribeEvents", start);
  assert.ok(eventStart > start, "必须订阅会话实时事件");
  const eventEnd = source.indexOf("});\n    window.addEventListener", eventStart);
  const eventBlock = source.slice(eventStart, eventEnd > eventStart ? eventEnd : eventStart + 2200);
  assert.match(eventBlock, /event\.sessionKey && event\.sessionKey !== sessionKey/);
  assert.match(eventBlock, /session\.done/);
  assert.match(eventBlock, /session\.stream\.reset/);
  assert.match(eventBlock, /ws\.reconnected/);
  assert.match(eventBlock, /scheduleTailRefresh\(\)/);

  assert.match(source, /window\.addEventListener\("focus", scheduleTailRefresh\)/);
  assert.match(source, /document\.addEventListener\("visibilitychange", onVisibility\)/);
  assert.match(source, /if \(document\.visibilityState === "visible"\) scheduleTailRefresh\(\)/);

  const cleanupAt = source.indexOf("return () => {", eventStart);
  const cleanup = source.slice(cleanupAt, cleanupAt + 700);
  assert.match(cleanup, /unsubscribe\(\)/);
  assert.match(cleanup, /window\.removeEventListener\("focus", scheduleTailRefresh\)/);
  assert.match(cleanup, /document\.removeEventListener\("visibilitychange", onVisibility\)/);
  assert.match(cleanup, /window\.clearTimeout\(tailRefreshTimerRef\.current\)/);
});
