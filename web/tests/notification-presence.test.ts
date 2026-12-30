import { expect, it } from "vitest";
import { isForegroundSelfNode } from "../src/shared/notificationPresence";

it("assigns foreground notification ownership only to a visible connected self-node socket", () => {
  expect(isForegroundSelfNode("self", "self", true, true)).toBe(true);
  expect(isForegroundSelfNode("remote", "self", true, true)).toBe(false);
  expect(isForegroundSelfNode("self", "self", false, true)).toBe(false);
  expect(isForegroundSelfNode("self", "self", true, false)).toBe(false);
  expect(isForegroundSelfNode("", "self", true, true)).toBe(false);
  expect(isForegroundSelfNode("self", "", true, true)).toBe(false);
});
