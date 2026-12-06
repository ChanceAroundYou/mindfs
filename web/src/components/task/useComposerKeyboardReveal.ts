import { useEffect } from "react";
import type { RefObject } from "react";
import { alignPanelToBottom } from "./conversationScroll";

/**
 * 键盘动画 / 面板高度过渡期间连续对齐的帧数。软键盘弹起时 visualViewport 会
 * 分多帧变矮，PanelShell 的高度更新也排在这些事件之后；只对齐一次会停在
 * 旧布局的底部，露出输入框却看不到下面的胶囊。
 */
export const KEYBOARD_REVEAL_FRAMES = 12;

/**
 * 移动端输入区被软键盘遮挡时，把面板滚到真正的底部。
 *
 * 键盘只改 visualViewport，不改布局视口；PanelShell 已经把面板高度收进
 * visualViewport.height，但滚动容器 `.mindfs-panel-body` 的 scrollTop 不会自己动。
 * 浏览器最多把获得焦点的那一行露出来，输入框本身、以及它下面的「执行详情 /
 * 监管记录」胶囊仍在键盘底下。这里在输入区获得焦点、以及键盘动画期间视口变矮时，
 * 复用面板级的 alignPanelToBottom（对齐到容器 scrollHeight - clientHeight）：
 * 输入框 + 胶囊 + 收尾区一起进入可视区，且不引入任何固定高度补偿。
 */
export function useComposerKeyboardReveal(
  composerRef: RefObject<HTMLElement | null>,
  anchorRef: RefObject<HTMLElement | null>,
) {
  useEffect(() => {
    const composer = composerRef.current;
    const anchor = anchorRef.current;
    if (!composer || !anchor) return;
    const view = typeof window === "undefined" ? null : window.visualViewport;

    let focused = false;
    let frame: number | null = null;
    let focusTimer: number | null = null;
    let lastHeight = view ? view.height : 0;

    const reveal = () => {
      if (frame !== null) window.cancelAnimationFrame(frame);
      let remaining = KEYBOARD_REVEAL_FRAMES;
      const step = () => {
        frame = null;
        alignPanelToBottom(anchor);
        remaining -= 1;
        if (remaining > 0) frame = window.requestAnimationFrame(step);
      };
      frame = window.requestAnimationFrame(step);
    };

    const onFocusIn = () => {
      focused = true;
      reveal();
    };
    const onFocusOut = () => {
      // focusout 早于下一个 focusin：等一拍再判断焦点是否仍在输入区内。
      if (focusTimer !== null) window.clearTimeout(focusTimer);
      focusTimer = window.setTimeout(() => {
        focusTimer = null;
        const active = document.activeElement;
        focused = !!active && composer.contains(active);
      }, 0);
    };
    const onViewportResize = () => {
      if (!view) return;
      const height = view.height;
      // 只处理变矮（键盘弹起）；收起键盘时内容会回到视口内，不需要抢滚动。
      const shrank = height < lastHeight;
      lastHeight = height;
      if (focused && shrank) reveal();
    };

    composer.addEventListener("focusin", onFocusIn);
    composer.addEventListener("focusout", onFocusOut);
    view?.addEventListener("resize", onViewportResize);
    return () => {
      if (frame !== null) window.cancelAnimationFrame(frame);
      if (focusTimer !== null) window.clearTimeout(focusTimer);
      composer.removeEventListener("focusin", onFocusIn);
      composer.removeEventListener("focusout", onFocusOut);
      view?.removeEventListener("resize", onViewportResize);
    };
  }, [anchorRef, composerRef]);
}