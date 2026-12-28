import { useCallback, useEffect, useState } from "react";
import { isNativeShellRuntime } from "../services/platform/runtime";
import { isNativeLauncherOrigin, nativeLauncherURL, normalizeSystemBarColor, isDarkColor, isTextEditableTarget, isIOSWebKit, syncViewportHeight, syncViewportHeightAfterKeyboardChange, installKeyboardPanLock } from "./nativeShellUtils";

export function useNativeShellLifecycle() {
  const [ready] = useState(() => !isNativeLauncherOrigin());
  const goToLauncher = useCallback(() => {
    if (typeof window === "undefined") return;
    window.location.assign(nativeLauncherURL());
  }, []);



  useEffect(() => {
    if (typeof window === "undefined") {
      return;
    }

    syncViewportHeight();
    window.addEventListener("resize", syncViewportHeight);
    window.addEventListener("orientationchange", syncViewportHeight);
    window.addEventListener("focusin", syncViewportHeightAfterKeyboardChange);
    window.addEventListener("focusout", syncViewportHeightAfterKeyboardChange);
    window.addEventListener("mindfs:safe-area-updated", syncViewportHeight as EventListener);
    window.visualViewport?.addEventListener("resize", syncViewportHeight);
    window.visualViewport?.addEventListener("scroll", syncViewportHeight);
    const uninstallKeyboardPanLock = installKeyboardPanLock();
    // 浏览器/PWA 里让键盘覆盖内容而不是挤小视口：装成 PWA 时挤小的那段会露出壳的
    // 窗口底色（安装时从 manifest 烧进去的），暗色闪白、浅色闪黑，怎么选都错。

    if (!isNativeShellRuntime()) {
      return () => {
        window.removeEventListener("resize", syncViewportHeight);
        window.removeEventListener("orientationchange", syncViewportHeight);
        window.removeEventListener("focusin", syncViewportHeightAfterKeyboardChange);
        window.removeEventListener("focusout", syncViewportHeightAfterKeyboardChange);
        window.removeEventListener("mindfs:safe-area-updated", syncViewportHeight as EventListener);
        window.visualViewport?.removeEventListener("resize", syncViewportHeight);
        window.visualViewport?.removeEventListener("scroll", syncViewportHeight);
        uninstallKeyboardPanLock();
      };
    }

    const nativeCapacitor = (window as Window & {
      Capacitor?: { isPluginAvailable?: (name: string) => boolean };
    }).Capacitor;
    const hasPlugin = (name: string) =>
      typeof nativeCapacitor?.isPluginAvailable === "function"
        ? nativeCapacitor.isPluginAvailable(name)
        : false;

    let cleanupThemeSync: (() => void) | undefined;

    let disposed = false;
    if (hasPlugin("StatusBar")) {
      void import("@capacitor/status-bar")
        .then(async ({ StatusBar, Style }) => {
          if (disposed) return;
          await StatusBar.setOverlaysWebView({ overlay: true });
          if (disposed) return;

          // The safe area belongs to the shell. Sampling below it can pick up
          // the Router tabs' translucent background instead of the status bar.
          const media = window.matchMedia("(prefers-color-scheme: dark)");
          const syncStatusBar = async () => {
            const color = normalizeSystemBarColor(
              getComputedStyle(document.documentElement).getPropertyValue("--mindfs-system-bar-bg"),
              media.matches ? "#020617" : "#ffffff",
            );
            await StatusBar.setStyle({ style: isDarkColor(color) ? Style.Dark : Style.Light });
            if (!disposed) await StatusBar.setBackgroundColor({ color });
          };

          let frame: number | undefined;
          const scheduleSync = () => {
            if (frame !== undefined || disposed) return;
            frame = window.requestAnimationFrame(() => {
              frame = undefined;
              void syncStatusBar().catch(error => console.warn("[capacitor-status-bar] sync failed", error));
            });
          };
          const observer = new MutationObserver(scheduleSync);
          observer.observe(document.documentElement, {
            attributes: true,
            attributeFilter: ["class", "data-theme"],
          });
          // Android restores the OS preference on resume, even for a fixed app theme.
          const events = ["pageshow", "focus", "mindfs:safe-area-updated", "mindfs:native-theme-changed"];
          for (const name of events) window.addEventListener(name, scheduleSync);
          document.addEventListener("visibilitychange", scheduleSync);
          if (media.addEventListener) media.addEventListener("change", scheduleSync);
          else media.addListener(scheduleSync);
          cleanupThemeSync = () => {
            if (frame !== undefined) window.cancelAnimationFrame(frame);
            observer.disconnect();
            for (const name of events) window.removeEventListener(name, scheduleSync);
            document.removeEventListener("visibilitychange", scheduleSync);
            if (media.removeEventListener) media.removeEventListener("change", scheduleSync);
            else media.removeListener(scheduleSync);
          };
          scheduleSync();
        })
        .catch(error => console.warn("[capacitor-status-bar] overlay unavailable", error));
    }

    const scrollFocusedIntoView = () => {
      if (isIOSWebKit()) {
        syncViewportHeightAfterKeyboardChange();
        return;
      }
      const target = document.activeElement;
      if (!isTextEditableTarget(target)) {
        return;
      }
      window.setTimeout(() => {
        try {
          target.scrollIntoView({ block: "nearest", inline: "nearest", behavior: "smooth" });
        } catch {
          target.scrollIntoView();
        }
      }, 180);
    };

    const onFocusIn = (event: FocusEvent) => {
      if (isTextEditableTarget(event.target)) {
        scrollFocusedIntoView();
      }
    };
    document.addEventListener("focusin", onFocusIn);
    const onViewportResize = () => {
      scrollFocusedIntoView();
    };
    window.visualViewport?.addEventListener("resize", onViewportResize);

    const onBackRequest = () => {
      // cancelable：应用内有层可关时监听方要 preventDefault 挡住 Capacitor 的
      // 默认退出。事件不可取消的话 preventDefault 静默失效，按一次返回会
      // 「先关掉面板、紧接着整个应用退出」。
      const event = new CustomEvent("mindfs:android-back-request", { cancelable: true });
      window.dispatchEvent(event);
    };

    let removeListener: (() => void) | undefined;
    if (hasPlugin("App")) {
      void import("@capacitor/app")
        .then(async ({ App: CapApp }) => {
          try {
            const handle = await CapApp.addListener("backButton", () => {
              onBackRequest();
            });
            removeListener = () => {
              void handle.remove();
            };
          } catch (error) {
            console.warn("[capacitor-app] backButton listener unavailable", error);
          }
        })
        .catch((error) => {
          console.warn("[capacitor-app] failed to load plugin", error);
        });
    }

    return () => {
      window.removeEventListener("resize", syncViewportHeight);
      window.removeEventListener("orientationchange", syncViewportHeight);
      window.removeEventListener("focusin", syncViewportHeightAfterKeyboardChange);
      window.removeEventListener("focusout", syncViewportHeightAfterKeyboardChange);
      window.removeEventListener("mindfs:safe-area-updated", syncViewportHeight as EventListener);
      window.visualViewport?.removeEventListener("resize", syncViewportHeight);
      window.visualViewport?.removeEventListener("scroll", syncViewportHeight);
      disposed = true;
      cleanupThemeSync?.();
      document.removeEventListener("focusin", onFocusIn);
      window.visualViewport?.removeEventListener("resize", onViewportResize);
      uninstallKeyboardPanLock();
      removeListener?.();
    };
  }, []);

  return { ready, goToLauncher };
}
