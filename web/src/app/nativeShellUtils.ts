import { getNativePlatform, isAndroidRuntime, isNativeShellRuntime } from "../services/platform/runtime";





export function isNativeLauncherOrigin(): boolean {
  if (!isNativeShellRuntime() || typeof window === "undefined") {
    return false;
  }
  const hostname = window.location.hostname.toLowerCase();
  return hostname === "localhost" || hostname === "127.0.0.1" || hostname === "mindfs.local";
}





export function nativeLauncherURL(): string {
  if (typeof window === "undefined") {
    return "http://localhost";
  }
  const hostname = window.location.hostname.toLowerCase();
  if (hostname === "mindfs.local") {
    return "https://mindfs.local/index.html";
  }
  return "http://localhost";
}





export function normalizeSystemBarColor(input: string, fallback: string): string {
  const value = input.trim();
  if (!value) {
    return fallback;
  }
  if (/^#[0-9a-f]{6}$/i.test(value)) {
    return value.toLowerCase();
  }
  const rgbMatch = value.match(/^rgba?\(([^)]+)\)$/i);
  if (!rgbMatch) {
    return fallback;
  }
  const parts = rgbMatch[1]
    .split(",")
    .slice(0, 3)
    .map((part) => Number.parseInt(part.trim(), 10));
  if (parts.length !== 3 || parts.some((part) => Number.isNaN(part) || part < 0 || part > 255)) {
    return fallback;
  }
  return `#${parts.map((part) => part.toString(16).padStart(2, "0")).join("")}`;
}

export function isDarkColor(hexColor: string): boolean {
  const hex = hexColor.replace("#", "");
  const r = Number.parseInt(hex.slice(0, 2), 16) / 255;
  const g = Number.parseInt(hex.slice(2, 4), 16) / 255;
  const b = Number.parseInt(hex.slice(4, 6), 16) / 255;
  const [lr, lg, lb] = [r, g, b].map((channel) =>
    channel <= 0.03928 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4
  );
  const luminance = 0.2126 * lr + 0.7152 * lg + 0.0722 * lb;
  return luminance < 0.5;
}

export function isTextEditableTarget(target: EventTarget | null): target is HTMLElement {
  if (!(target instanceof HTMLElement)) {
    return false;
  }
  const tag = target.tagName;
  return (
    tag === "INPUT" ||
    tag === "TEXTAREA" ||
    target.isContentEditable
  );
}





export function isIOSWebKit(): boolean {
  if (typeof navigator === "undefined") {
    return false;
  }
  const userAgent = navigator.userAgent || "";
  return /iP(hone|ad|od)/.test(userAgent) || (
    navigator.platform === "MacIntel" &&
    Number((navigator as Navigator & { maxTouchPoints?: number }).maxTouchPoints || 0) > 1
  );
}





export let largestNativeViewportHeight = 0;
let nativeViewportWidth = 0;

export function readRootPixelVar(name: string): number {
  if (typeof document === "undefined") {
    return 0;
  }
  const value = getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  const parsed = Number.parseFloat(value);
  return Number.isFinite(parsed) ? Math.max(0, parsed) : 0;
}





/**
 * 键盘盖在内容上时，视口高度该扣多少：只扣「还没被视口缩小吃掉」的那部分键盘高度。
 * resizedBy 已经缩掉的部分不能再扣一次 —— 否则输入框会被顶高一整个键盘。
 * 原生壳注入 --mindfs-ime-bottom 报键盘高度（WebView 自己已经缩了，所以走这条）。
 */
export function keyboardAdjustedViewportHeight(input: {
  rawViewportHeight: number;
  largestViewportHeight: number;
  imeBottom: number;
}): number {
  const resizedBy = Math.max(0, input.largestViewportHeight - input.rawViewportHeight);
  const remainingImeOverlay = Math.max(0, input.imeBottom - resizedBy);
  return Math.max(320, input.rawViewportHeight - remainingImeOverlay);
}


export function syncViewportHeight(): void {
  if (typeof window === "undefined" || typeof document === "undefined") {
    return;
  }

  const visualViewport = window.visualViewport;
  const platform = getNativePlatform();
  const isNativeShell = platform !== "web";
  const rawViewportHeight = isNativeShell || !visualViewport
    ? window.innerHeight
    : visualViewport.height;
  let viewportHeight = rawViewportHeight;
  let viewportOffsetTop = 0;
  if (isNativeShell) {
    const imeBottom = readRootPixelVar("--mindfs-ime-bottom");
    if (platform === "android") {
      // adjustResize 可能先于原生键盘高度到达。编辑期间保留同一窗口的
      // 未缩小高度，否则下一次同步会把已缩掉的部分再扣一次。
      const editing = imeBottom > 0 || isTextEditableTarget(document.activeElement);
      largestNativeViewportHeight = editing && nativeViewportWidth === window.innerWidth
        ? Math.max(largestNativeViewportHeight, rawViewportHeight)
        : rawViewportHeight;
      nativeViewportWidth = window.innerWidth;
    } else if (imeBottom > 0) {
      largestNativeViewportHeight ||= rawViewportHeight;
    } else {
      largestNativeViewportHeight = rawViewportHeight;
    }
    viewportHeight = keyboardAdjustedViewportHeight({
      rawViewportHeight,
      largestViewportHeight: largestNativeViewportHeight,
      imeBottom,
    });
    if (platform === "android" && imeBottom > 0 && visualViewport) {
      // WebView 接管手势后即使 scrollY 为零，可视区域仍能移动。只补底部露出的
      // 空白，保留缩放时在页面内自由平移的空间，不超过键盘实际遮挡的范围。
      const visibleBottom = visualViewport.offsetTop + visualViewport.height;
      viewportOffsetTop = Math.max(0, Math.min(
        visualViewport.offsetTop, rawViewportHeight - viewportHeight, visibleBottom - viewportHeight,
      ));
    }
  } else if (visualViewport) {
    viewportOffsetTop = Math.max(0, visualViewport.offsetTop || 0);
  }
  document.documentElement.style.setProperty("--mindfs-viewport-height", `${viewportHeight}px`);
  document.documentElement.style.setProperty("--mindfs-viewport-offset-top", `${viewportOffsetTop}px`);
}





export function syncViewportHeightAfterKeyboardChange(): void {
  syncViewportHeight();
  window.scrollTo(0, 0);
  window.requestAnimationFrame(syncViewportHeight);
  window.requestAnimationFrame(() => window.scrollTo(0, 0));
  window.setTimeout(syncViewportHeight, 120);
  window.setTimeout(() => window.scrollTo(0, 0), 120);
  window.setTimeout(syncViewportHeight, 320);
  window.setTimeout(() => window.scrollTo(0, 0), 320);
}





export function canScrollTouchTarget(target: EventTarget | null, deltaY: number): boolean {
  if (!(target instanceof Element) || deltaY === 0) {
    return false;
  }

  let element: Element | null = target;
  while (element && element !== document.documentElement && element !== document.body) {
    const styles = window.getComputedStyle(element);
    const overflowY = styles.overflowY;
    const canScroll = (overflowY === "auto" || overflowY === "scroll") &&
      element.scrollHeight > element.clientHeight + 1;
    if (canScroll) {
      const scrollTop = element.scrollTop;
      const maxScrollTop = element.scrollHeight - element.clientHeight;
      if (deltaY > 0 && scrollTop > 0) {
        return true;
      }
      if (deltaY < 0 && scrollTop < maxScrollTop - 1) {
        return true;
      }
    }
    element = element.parentElement;
  }
  return false;
}





export function shouldInstallKeyboardPanLock(env: { iosWebKit: boolean; androidRuntime: boolean }): boolean {
  return env.iosWebKit || env.androidRuntime;
}

export type KeyboardPanDecision = {
  hasEditableFocus: boolean;
  touchCount: number;
  targetScrollable: boolean;
};

export function shouldBlockKeyboardPan(decision: KeyboardPanDecision): boolean {
  if (!decision.hasEditableFocus) {
    return false;
  }
  if (decision.touchCount !== 1) {
    return false;
  }
  if (decision.targetScrollable) {
    return false;
  }
  return true;
}

export function installKeyboardPanLock(): () => void {
  if (!shouldInstallKeyboardPanLock({ iosWebKit: isIOSWebKit(), androidRuntime: isAndroidRuntime() })) {
    return () => {};
  }

  let lastTouchY = 0;
  let hasLastTouchY = false;
  let attached = false;
  let touchStartHandler: ((event: TouchEvent) => void) | null = null;
  let touchMoveHandler: ((event: TouchEvent) => void) | null = null;

  const detach = () => {
    if (!attached) {
      return;
    }
    if (touchStartHandler) {
      document.removeEventListener("touchstart", touchStartHandler);
    }
    if (touchMoveHandler) {
      document.removeEventListener("touchmove", touchMoveHandler);
    }
    touchStartHandler = null;
    touchMoveHandler = null;
    attached = false;
  };

  const attach = () => {
    if (attached) {
      return;
    }
    touchStartHandler = (event: TouchEvent) => {
      lastTouchY = event.touches[0]?.clientY || 0;
      hasLastTouchY = true;
    };
    touchMoveHandler = (event: TouchEvent) => {
      const activeElement = document.activeElement;
      if (!isTextEditableTarget(activeElement) || event.touches.length !== 1) {
        return;
      }
      const nextTouchY = event.touches[0]?.clientY || lastTouchY;
      const deltaY = hasLastTouchY ? nextTouchY - lastTouchY : 0;
      if (!hasLastTouchY) {
        lastTouchY = nextTouchY;
        hasLastTouchY = true;
        return;
      }
      lastTouchY = nextTouchY;
      const block = shouldBlockKeyboardPan({
        hasEditableFocus: isTextEditableTarget(activeElement),
        touchCount: event.touches.length,
        targetScrollable: canScrollTouchTarget(event.target, deltaY),
      });
      if (!block) {
        return;
      }
      event.preventDefault();
      window.scrollTo(0, 0);
    };
    document.addEventListener("touchstart", touchStartHandler, { passive: true });
    document.addEventListener("touchmove", touchMoveHandler, { passive: false });
    attached = true;
  };

  const syncAttachState = () => {
    if (isTextEditableTarget(document.activeElement)) {
      attach();
    } else {
      detach();
    }
  };

  const onFocusIn = () => {
    syncAttachState();
  };
  const onFocusOut = () => {
    // 延迟一帧再卸载，避免 focusout 与 blur 时序导致卸载过早。
    window.setTimeout(syncAttachState, 0);
  };
  document.addEventListener("focusin", onFocusIn);
  document.addEventListener("focusout", onFocusOut);
  syncAttachState();

  return () => {
    detach();
    document.removeEventListener("focusin", onFocusIn);
    document.removeEventListener("focusout", onFocusOut);
  };
}
