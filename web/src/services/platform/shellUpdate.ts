// 服务端前端 bundle 的更新检测。
//
// 背景：`index.html` 是 no-cache、哈希资源是 immutable，所以**冷启动**一定会拿到新壳；
// 但浏览器标签页 / Capacitor WebView 是会长期存活的 SPA —— 页面不重载，旧 bundle 就
// 一直跑。RC/打包部署后用户截图仍是旧界面，根因不是 HTTP 缓存头，而是没有「回到前台
// 时发现服务端换壳」的路径。
//
// 这里让服务端在 index.html 里写入构建戳，页面回到前台时通过同源 API 读一次最新值；
// 变了就重载一次。用 `/api/` 而不是直接 fetch index.html，是因为 Service Worker 对
// 非导航的静态请求是 cache-first/stale-while-revalidate，会把旧 index 再喂回来。
import { pageServerPath } from "../net/base";

export const SHELL_RELOAD_STORAGE_KEY = "mindfs.shellReloadStamp";
const PROBE_INTERVAL_MS = 10 * 60 * 1000;

export type ShellReloadStorage = Pick<Storage, "getItem" | "setItem">;

/**
 * 同一个目标构建戳只尝试重载一次：防止「重载后仍是旧壳」时反复刷新。
 * current/next 任一为空（旧服务端没有这个 meta，或请求失败）都不动作。
 */
export function shouldReloadForShellStamp(
  current: string,
  next: string,
  storage: ShellReloadStorage | null,
): boolean {
  const from = current.trim();
  const to = next.trim();
  if (!from || !to || from === to || !storage) return false;
  try {
    if (storage.getItem(SHELL_RELOAD_STORAGE_KEY) === to) return false;
    storage.setItem(SHELL_RELOAD_STORAGE_KEY, to);
    return true;
  } catch {
    // 隐私模式等 storage 不可用：没有防循环手段，宁可不重载。
    return false;
  }
}

export function currentShellStamp(doc: Document = document): string {
  const meta = doc.querySelector('meta[name="mindfs-build-stamp"]');
  return meta?.getAttribute("content")?.trim() ?? "";
}

/** 当前入口 bundle 文件名，例如 index-BeCP5qwp.js；用于「关于」页和故障回报。 */
export function currentShellBundleName(doc: Document = document): string {
  const script = doc.querySelector<HTMLScriptElement>('script[type="module"][src]');
  if (!script) return "";
  try {
    const url = new URL(script.src, doc.baseURI);
    return url.pathname.split("/").filter(Boolean).pop() ?? "";
  } catch {
    return "";
  }
}

function isEditing(doc: Document): boolean {
  const active = doc.activeElement as HTMLElement | null;
  if (!active) return false;
  return (
    active.tagName === "INPUT" ||
    active.tagName === "TEXTAREA" ||
    active.isContentEditable === true
  );
}

function sessionStorageOrNull(win: Window): Storage | null {
  try {
    return win.sessionStorage;
  } catch {
    return null;
  }
}

/**
 * 回到前台 / 联网 / 每 10 分钟检查一次服务端构建戳。
 * 正在输入时不重载，避免吞掉未发送内容；下一次触发会重试。
 */
export function installShellUpdateGuard(win: Window = window): () => void {
  if (import.meta.env.DEV) return () => {};
  let probing = false;

  const check = async () => {
    if (probing) return;
    if (win.document.visibilityState === "hidden") return;
    if (isEditing(win.document)) return;
    probing = true;
    try {
      const response = await win.fetch(pageServerPath("/api/app/shell-version"), {
        cache: "no-store",
        credentials: "same-origin",
        headers: { Accept: "application/json" },
      });
      if (!response.ok) return;
      const payload = (await response.json()) as { stamp?: unknown };
      const next = typeof payload.stamp === "string" ? payload.stamp : "";
      if (shouldReloadForShellStamp(currentShellStamp(win.document), next, sessionStorageOrNull(win))) {
        win.location.reload();
      }
    } catch {
      // 离线或网关错误：保留当前界面，等下一次回到前台再试。
    } finally {
      probing = false;
    }
  };

  const onVisible = () => {
    if (win.document.visibilityState === "visible") void check();
  };

  win.addEventListener("focus", onVisible);
  win.document.addEventListener("visibilitychange", onVisible);
  win.addEventListener("online", onVisible);
  const timer = win.setInterval(() => void check(), PROBE_INTERVAL_MS);
  void check();

  return () => {
    win.removeEventListener("focus", onVisible);
    win.document.removeEventListener("visibilitychange", onVisible);
    win.removeEventListener("online", onVisible);
    win.clearInterval(timer);
  };
}

/**
 * 「关于」页的手动兜底：注销 Service Worker、清掉 MindFS 的 Cache Storage，再重载。
 * 原生壳本来就不注册 Service Worker，等价于让 WebView 重新走一次网络。
 */
export async function forceRefreshShell(win: Window = window): Promise<void> {
  try {
    if ("serviceWorker" in win.navigator) {
      const registrations = await win.navigator.serviceWorker.getRegistrations();
      await Promise.all(
        registrations.map((registration) => registration.unregister().catch(() => false)),
      );
    }
  } catch {
    // 注销失败不阻塞重载：下面仍会清缓存并重新请求入口。
  }
  try {
    if ("caches" in win) {
      const keys = await win.caches.keys();
      await Promise.all(
        keys.filter((key) => key.startsWith("mindfs-")).map((key) => win.caches.delete(key)),
      );
    }
  } catch {
    // 无 Cache Storage 的运行时直接跳过。
  }
  try {
    win.sessionStorage.removeItem(SHELL_RELOAD_STORAGE_KEY);
  } catch {
    // 忽略隐私模式。
  }
  win.location.reload();
}