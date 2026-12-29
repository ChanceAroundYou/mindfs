import { afterEach, expect, it } from "vitest";
import { loadChatAutoAppendPreference, persistChatAutoAppendPreference } from "../src/shared/chatQueuePreference";
import { buildSessionMessage } from "../src/services/session/sessionOutbound";

afterEach(() => persistChatAutoAppendPreference(true));

it("persists auto-append preference and limits opt-out to chat message frames", () => {
  persistChatAutoAppendPreference(false);
  expect(loadChatAutoAppendPreference()).toBe(false);
  const chat = buildSessionMessage({ requestId: "id", rootId: "r", sessionKey: "s", content: "x", type: "chat", agent: "claude" });
  expect(chat.payload.disable_auto_steer).toBe(true);
  const command = buildSessionMessage({ requestId: "id", rootId: "r", sessionKey: "s", content: "x", type: "command", agent: "" });
  expect(command.payload).not.toHaveProperty("disable_auto_steer");
});
