const CHAT_AUTO_APPEND_STORAGE_KEY = "mindfs-chat-auto-append";
let unavailableStorageValue: boolean | undefined;

/** Ordinary chat messages prefer in-turn append when the server offers a ticket. */
export function loadChatAutoAppendPreference(): boolean {
  try {
    return window.localStorage.getItem(CHAT_AUTO_APPEND_STORAGE_KEY) !== "0";
  } catch {
    return unavailableStorageValue ?? true;
  }
}

export function persistChatAutoAppendPreference(enabled: boolean): void {
  try {
    window.localStorage.setItem(CHAT_AUTO_APPEND_STORAGE_KEY, enabled ? "1" : "0");
    unavailableStorageValue = undefined;
  } catch {
    unavailableStorageValue = enabled;
  }
}
