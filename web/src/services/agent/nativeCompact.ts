import { protectedJSON } from "../net/api";
import { appPath } from "../net/base";
export type NativeCompactSettings = { available: boolean; enabled: boolean };

const path = "/api/agents/antigravity/native-compact";
const eventName = "mindfs:native-compact-changed";
export const fetchNativeCompact = (nodeId: string) => protectedJSON<NativeCompactSettings>(appPath(path, nodeId));
export const saveNativeCompact = (nodeId: string, enabled: boolean) => protectedJSON<NativeCompactSettings>(appPath(path, nodeId), {
  method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ enabled }),
});
export function notifyNativeCompact(nodeId: string) { window.dispatchEvent(new CustomEvent(eventName, { detail: nodeId })); }
export function subscribeNativeCompact(handler: (nodeId: string) => void) {
  const listener = (event: Event) => handler((event as CustomEvent<string>).detail);
  window.addEventListener(eventName, listener);
  return () => window.removeEventListener(eventName, listener);
}
