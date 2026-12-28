import { buildURLSearch, readURLState, type URLState } from "../../shared/navigationURL";

export type BackLayer = { close: () => void };
export const ANDROID_BACK_EVENT = "mindfs:android-back-request";
const layers: BackLayer[] = [];
let currentIndex = 0;
let restoring = 0;
let returningFromLayer = false;
export const NAVIGATION_CHANGE_EVENT = "mindfs:navigation-change";
function notifyNavigation(): void { window.dispatchEvent(new Event(NAVIGATION_CHANGE_EVENT)); }

type HistoryState = { mindfsIndex?: number; mindfsTarget?: URLState; [key: string]: unknown };

export function registerBackLayer(layer: BackLayer): () => void {
  layers.push(layer);
  return () => { const i = layers.lastIndexOf(layer); if (i >= 0) layers.splice(i, 1); };
}
export function hasBackLayer(): boolean { return layers.length > 0; }
export function closeTopBackLayer(): boolean {
  const layer = layers.pop();
  if (!layer) return false;
  layer.close();
  return true;
}

function targetURL(target: URLState): string {
  return `${window.location.pathname}${buildURLSearch(target)}${window.location.hash}`;
}
function identity(target: URLState): string {
  return JSON.stringify([target.root, target.node || "", target.view || "", target.session,
    target.file, target.task || "", target.taskRoot || "", target.taskNode || "", target.router || ""]);
}
export function initializeNavigation(): void {
  const state = (window.history.state || {}) as HistoryState;
  currentIndex = typeof state.mindfsIndex === "number" ? state.mindfsIndex : 0;
  const target = readURLState();
  window.history.replaceState({ ...state, mindfsIndex: currentIndex, mindfsTarget: target }, "", window.location.href);
}
/** Record a destination once. Changes to cursor and plugin query update the current entry. */
export function navigateURLState(target: URLState): void {
  if (restoring) return;
  const state = (window.history.state || {}) as HistoryState;
  if (typeof state.mindfsIndex !== "number") initializeNavigation();
  const old = readURLState();
  const same = identity(old) === identity(target);
  if (!same) currentIndex += 1;
  const next = { ...window.history.state, mindfsIndex: currentIndex, mindfsTarget: target };
  if (same) window.history.replaceState(next, "", targetURL(target));
  else window.history.pushState(next, "", targetURL(target));
  notifyNavigation();
}
export function replaceNavigationTarget(target: URLState): void {
  const state = (window.history.state || {}) as HistoryState;
  if (typeof state.mindfsIndex !== "number") initializeNavigation();
  window.history.replaceState({ ...window.history.state, mindfsIndex: currentIndex, mindfsTarget: target }, "", targetURL(target));
  notifyNavigation();
}
export function beginNavigationRestore(): void { restoring++; }
export function endNavigationRestore(): void { restoring = Math.max(0, restoring - 1); }
export function updateNavigationIndex(event: PopStateEvent): boolean {
  if (returningFromLayer) { returningFromLayer = false; return false; }
  const index = (event.state as HistoryState | null)?.mindfsIndex;
  if (hasBackLayer()) {
    closeTopBackLayer();
    returningFromLayer = true;
    if (typeof index === "number" && index > currentIndex) window.history.back();
    else window.history.forward();
    return false;
  }
  if (typeof index === "number") currentIndex = index;
  notifyNavigation();
  return true;
}
export function hasViewHistoryEntry(): boolean { return currentIndex > 0; }
export function navigateBack(): boolean {
  if (hasBackLayer()) return closeTopBackLayer();
  if (!hasViewHistoryEntry()) return false;
  window.history.back();
  return true;
}
export function installBackNavigation(): () => void {
  initializeNavigation();
  const handler = (event: Event) => { if (navigateBack()) event.preventDefault(); };
  window.addEventListener(ANDROID_BACK_EVENT, handler);
  return () => window.removeEventListener(ANDROID_BACK_EVENT, handler);
}
