import { registerPlugin } from "@capacitor/core";
import { appPath, appURL } from "./base";
import { getNodes, isSelfNodeConnection } from "./nodeRegistry";
import { getNativeBridge } from "../platform/nativeBridge";
import { isNativeShellRuntime, supportsCustomNativePlugins } from "../platform/runtime";
import { BRAND } from "../../shared/brand";
import { isForegroundSelfNode } from "../../shared/notificationPresence";
import { sessionService } from "../session";

type ReplyPollerPlugin = {
  configure(options: {
    apiBaseUrl?: string;
    waitUrl?: string;
    token?: string;
    nodes?: Array<{ id: string; url: string; waitUrl: string; self: boolean }>;
    viewing?: string;
  }): Promise<void>;
  dismiss(options: { nodeId: string; rootId: string; sessionKey: string }): Promise<void>;
  testAlert(): Promise<{ error?: string; diag?: string }>;
  debugStatus(): Promise<{ debug?: string }>;
  batteryStatus(): Promise<{ ignoring?: boolean; error?: string }>;
  requestBatteryExemption(): Promise<{ ignoring?: boolean; error?: string }>;
  openAppBatterySettings(): Promise<{ opened?: string; error?: string }>;
};

type NativeReplyPollerBridge = {
  configure?: (payload: string) => void;
  dismiss?: (nodeId: string, rootId: string, sessionKey: string) => void;
  takePendingSession?: () => string;
};

type NativeReplyPollerSyncWindow = Window & {
  MindFSReplyPoller?: NativeReplyPollerBridge;
  __mindfsLatestReplyPollerConfig?: ReplyPollerConfigPayload;
  __mindfsPendingReplySession?: { nodeId?: string; rootId: string; sessionKey: string };
};

const ReplyPoller = registerPlugin<ReplyPollerPlugin>("ReplyPoller");

type ReplyPollerConfigPayload = {
  apiBaseUrl: string;
};

let viewingKey = "";
let lastViewingKey = "";
let syncTimer: number | null = null;
let listenersBound = false;

/** 用户当前正在看的会话（nodeId␟rootId␟sessionKey）；原生靠它抑制「你正在看的这条」。 */
export function setNativeReplyViewing(nodeId: string, rootId: string, sessionKey: string): void {
  lastViewingKey = nodeId || rootId || sessionKey
    ? `${nodeId}\u001f${rootId}\u001f${sessionKey}`
    : "";
  viewingKey = isPageHidden() ? "" : lastViewingKey;
  scheduleNativeReplyPollerSync();
}

/** 主区切走（文件/看板/工作台）时调用：不再是「正在看这条会话」，但记住它以便切回来恢复。 */
export function clearNativeReplyViewing(): void {
  viewingKey = "";
  scheduleNativeReplyPollerSync();
}

/** 主区切回对话时调用。 */
export function restoreNativeReplyViewing(): void {
  viewingKey = isPageHidden() ? "" : lastViewingKey;
  scheduleNativeReplyPollerSync();
}

function isPageHidden(): boolean {
  return typeof document !== "undefined" && document.visibilityState === "hidden";
}

function scheduleNativeReplyPollerSync(): void {
  if (typeof window === "undefined") {
    return;
  }
  if (syncTimer !== null) {
    window.clearTimeout(syncTimer);
  }
  syncTimer = window.setTimeout(() => {
    syncTimer = null;
    void syncNativeReplyPoller();
  }, 300);
}

function absoluteNodeURL(path: string, nodeId: string): string {
  if (typeof window === "undefined") {
    return "";
  }
  try {
    return new URL(appPath(path, nodeId), window.location.href).toString();
  } catch {
    return "";
  }
}

export async function syncNativeReplyPoller(): Promise<void> {
  const native = getNativeBridge();
  const bridge = (window as NativeReplyPollerSyncWindow).MindFSReplyPoller;
  // 原生桥在不在，看的是桥本身，不看平台名：壳可能回报 "native"（认不出具体平台）但桥是齐的。
  const hasNativeBridge = typeof native?.configureReplyPoller === "function" || typeof bridge?.configure === "function";
  if (!isNativeShellRuntime() && !hasNativeBridge) {
    return;
  }
  // iOS 壳刻意没有后台轮询服务（无 Swift 插件、无 APNs，理由见 docs/ios-shell.md）：
  // 回复提醒走前端既有链路 —— 提示音 + 未读徽标 + useReplyingSessionPoll 的 5s/visible-only 轮询。
  if (!hasNativeBridge && !supportsCustomNativePlugins()) {
    return;
  }
  bindNativeReplyPollerListeners();
  const apiBaseUrl = nativeReplyPollerBaseURL();
  // 每个节点的完整 URL 由这里算（节点路由、user= 账户参数、挂载前缀都在 appPath 里）。
  // 原生只负责 GET，不许自己拼 —— 它只拿得到 origin，拼出来就是 404。
  // 同一节点给两条：url 是普通轮询（降级路径），waitUrl 是长轮询（近实时提醒）。
  const nodes = getNodes()
    .map((node) => {
      const id = String(node.id || "").trim();
      const self = isSelfNodeConnection(node);
      return {
        id,
        url: absoluteNodeURL("/api/replying-sessions", id),
        waitUrl: absoluteNodeURL("/api/replying-sessions/wait", id),
        self: self && isForegroundSelfNode(id, sessionService.nodeId, true, sessionService.isConnected),
      };
    })
    .filter((node) => !!node.id)
    .filter((node) => /^https?:\/\//i.test(node.url));
  if (!nodes.length && !/^https?:\/\//i.test(apiBaseUrl)) {
    return;
  }
  // 单节点兜底：apiBaseUrl 与 waitUrl 成对下发（有节点表时两条一起留空，原生只按节点表逐节点等待）。
  const fallbackBaseUrl = nodes.length ? "" : apiBaseUrl;
  const payload = {
    apiBaseUrl: fallbackBaseUrl,
    waitUrl: fallbackBaseUrl ? `${fallbackBaseUrl}/api/replying-sessions/wait` : "",
    nodes,
    viewing: viewingKey,
  };
  rememberLatestReplyPollerConfig({ apiBaseUrl: apiBaseUrl || nodes[0]?.url || "" });
  if (typeof native?.configureReplyPoller === "function") {
    await native.configureReplyPoller(JSON.stringify(payload));
    return;
  }
  if (typeof bridge?.configure === "function") {
    bridge.configure(JSON.stringify(payload));
    return;
  }
  await ReplyPoller.configure(payload);
}

function bindNativeReplyPollerListeners(): void {
  if (listenersBound || typeof window === "undefined") {
    return;
  }
  listenersBound = true;
  document.addEventListener("visibilitychange", () => {
    viewingKey = isPageHidden() ? "" : lastViewingKey;
    scheduleNativeReplyPollerSync();
  });
  sessionService.dispatcher.subscribeEvents((event) => {
    if (["ws.connecting", "ws.connected", "ws.reconnecting", "ws.reconnected", "ws.closed"].includes(String(event?.type || ""))) {
      scheduleNativeReplyPollerSync();
    }
  });
  window.addEventListener("mindfs:nodes-changed", () => scheduleNativeReplyPollerSync());
}

function rememberLatestReplyPollerConfig(payload: ReplyPollerConfigPayload): void {
  if (typeof window === "undefined") {
    return;
  }
  (window as NativeReplyPollerSyncWindow).__mindfsLatestReplyPollerConfig = payload;
}

// 单节点兜底地址（节点表为空时用）：只到 origin + 挂载前缀，不带查询串。
function nativeReplyPollerBaseURL(): string {
  const direct = appURL("/");
  if (typeof window === "undefined") {
    return /^https?:\/\//i.test(direct) ? stripQueryAndSlash(direct) : "";
  }
  try {
    const resolved = new URL(direct, window.location.href);
    if (/^https?:$/i.test(resolved.protocol)) {
      return `${resolved.protocol}//${resolved.host}${resolved.pathname.replace(/\/+$/, "")}`;
    }
  } catch {
    // Fall through to origin-only fallback.
  }
  const origin = window.location.origin || "";
  if (/^https?:\/\//i.test(origin)) {
    return origin.replace(/\/+$/, "");
  }
  return "";
}

function stripQueryAndSlash(url: string): string {
  return url.split(/[?#]/)[0].replace(/\/+$/, "");
}



export async function dismissNativeReplyNotification(nodeId: string, rootId: string, sessionKey: string): Promise<void> {
  const native = getNativeBridge();
  const bridge = (window as NativeReplyPollerSyncWindow).MindFSReplyPoller;
  try {
    if (typeof native?.dismissReplyNotification === "function") {
      await native.dismissReplyNotification({ nodeId, rootId, sessionKey });
      return;
    }
    if (typeof bridge?.dismiss === "function") {
      bridge.dismiss(nodeId, rootId, sessionKey);
      return;
    }
    if (!supportsCustomNativePlugins()) {
      // iOS 壳没有原生通知可撤销（见 docs/ios-shell.md），静默返回，不去敲不存在的插件。
      return;
    }
    await ReplyPoller.dismiss({ nodeId, rootId, sessionKey });
  } catch {
    // ignore
  }
}

export function takePendingReplySession(): { nodeId?: string; rootId: string; sessionKey: string } | null {
  const bridge = (window as NativeReplyPollerSyncWindow).MindFSReplyPoller;
  try {
    let raw = "";
    if (typeof bridge?.takePendingSession === "function") {
      raw = bridge.takePendingSession() || "";
    }
    if (!raw) {
      const pending = (window as NativeReplyPollerSyncWindow).__mindfsPendingReplySession;
      if (pending && pending.rootId && pending.sessionKey) {
        (window as NativeReplyPollerSyncWindow).__mindfsPendingReplySession = undefined;
        return { nodeId: pending.nodeId || "", rootId: pending.rootId, sessionKey: pending.sessionKey };
      }
      return null;
    }
    const parsed = JSON.parse(raw);
    if (parsed && parsed.rootId && parsed.sessionKey) {
      return {
        nodeId: parsed.nodeId ? String(parsed.nodeId) : "",
        rootId: String(parsed.rootId),
        sessionKey: String(parsed.sessionKey),
      };
    }
  } catch {
    // ignore
  }
  return null;
}


// 返回给用户看的整段结论：投递结果（空 = 已发出）+ 最近一次后台轮询的实况。
// 「没有提醒」的三种成因（服务没跑 / 地址打错 / 接口报错）只有轮询记录能区分开。
export async function testNativeReplyAlert(): Promise<string> {
  let head = "测试提醒已发送";
  let diag = "";
  try {
    const result = await ReplyPoller.testAlert();
    if (result?.error) head = result.error;
    diag = result?.diag || "";
  } catch (ex) {
    head = ex instanceof Error ? ex.message : "测试提醒调用失败";
  }
  let poll = "";
  try {
    const result = await ReplyPoller.debugStatus();
    poll = describePollDebug(result?.debug || "");
  } catch {
    // 老版本 App 没有 debugStatus，只显示投递结果。
  }
  return [head, diag, poll].filter(Boolean).join("\n");
}

/** 电池优化白名单状态；老版本 app 没有这个插件方法，返回 null。 */
export async function readBatteryExemption(): Promise<boolean | null> {
  try {
    const result = await ReplyPoller.batteryStatus();
    if (typeof result?.ignoring !== "boolean") {
      return null;
    }
    return result.ignoring;
  } catch {
    return null;
  }
}

/** 申请「不受电池优化限制」：跳系统确认框，用户点允许后返回新状态。 */
export async function requestBatteryExemption(): Promise<boolean | null> {
  try {
    const result = await ReplyPoller.requestBatteryExemption();
    if (typeof result?.ignoring === "boolean") {
      return result.ignoring;
    }
    return null;
  } catch {
    return null;
  }
}

/**
 * 跳到系统的「本应用后台耗电」页面。
 *
 * AOSP 的电池优化豁免不覆盖国产 ROM 自己的省电策略：实测 ColorOS 上 deviceidle 白名单
 * 已放行、standby bucket 已 EXEMPTED、前台服务在跑，切后台约 2 分钟后进程仍会被
 * cgroup 冻结，闹钟被推迟到 +2d23h —— 只有 ROM 那份「允许后台运行 / 应用速冻」名单
 * 管用，而它没有公开 API，只能把用户送到页面。
 *
 * 返回原生实际打开的页面标识；老版本 App 没有这个方法时返回 null（调用方据此提示升级）。
 */
export async function openAppBatterySettings(): Promise<string | null> {
  try {
    const result = await ReplyPoller.openAppBatterySettings();
    if (typeof result?.opened === "string" && result.opened) {
      return result.opened;
    }
    return null;
  } catch {
    return null;
  }
}

export function describeBatterySettingsPage(opened: string | null): string {
  if (!opened) {
    return `当前 App 版本还不支持一键跳转：请到「设置 → 电池 → 应用耗电管理」里给 ${BRAND.name} 打开「允许后台运行」。`;
  }
  const where =
    opened === "oplus-power"
      ? "已打开「电池 → 应用耗电管理」"
      : opened === "app-details"
        ? "已打开本应用的系统详情页"
        : "已打开电池优化列表";
  return `${where}：请找到 ${BRAND.name} 并允许后台运行（OPPO/一加/realme 还需关掉「应用速冻」）。系统自带的电池优化豁免不等于这个名单，两个都要放行。`;
}

export function describeBatteryExemption(ignoring: boolean | null): string {  if (ignoring === null) {
    return "";
  }
  if (ignoring) {
    return "电池优化：已豁免";
  }
  return "电池优化：受限（系统可能在一段时间后清掉后台轮询；建议点右侧按钮允许后台运行）";
}

function describePollDebug(raw: string): string {
  if (!raw) {
    return "轮询：还没有记录 —— 后台服务没启动过（把 App 切到后台才会开始轮询）";
  }
  try {
    const data = JSON.parse(raw) as {
      ok?: boolean; sessions?: number; nodes?: number; apiBaseUrl?: string; error?: string; at?: string;
    };
    const state = data.ok ? `成功，${data.sessions ?? 0} 个会话` : `失败：${data.error || "未知错误"}`;
    const nodes = data.nodes ?? 0;
    const scope = data.apiBaseUrl
      ? `${nodes || 1} 个节点 · ${data.apiBaseUrl}`
      : `${nodes} 个节点`;
    return `轮询：${state} · ${scope} · ${data.at || ""}`;
  } catch {
    return raw;
  }
}
