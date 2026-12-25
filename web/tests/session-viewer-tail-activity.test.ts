import { describe, expect, it } from "vitest";
import { resolveSessionTailDisplay } from "../src/components/session/sessionViewerFormat";

describe("session tail activity timestamp", () => {
  it("uses the session activity time when a resumed turn has no newer visible exchange", () => {
    expect(
      resolveSessionTailDisplay(
        "2026-12-24T09:39:40.821Z",
        "2026-12-24T08:31:00.000Z",
      ),
    ).toEqual({ timestamp: "2026-12-24T09:39:40.821Z", hasNewerSessionActivity: true });
  });

  it("keeps the visible reply time when it already reflects the latest activity", () => {
    expect(
      resolveSessionTailDisplay(
        "2026-12-24T09:39:40.821Z",
        "2026-12-24T09:40:00.000Z",
      ),
    ).toEqual({ timestamp: "2026-12-24T09:40:00.000Z", hasNewerSessionActivity: false });
  });

  it("ignores missing or invalid session activity timestamps", () => {
    expect(resolveSessionTailDisplay("invalid", "2026-12-24T08:31:00.000Z")).toEqual({
      timestamp: "2026-12-24T08:31:00.000Z",
      hasNewerSessionActivity: false,
    });
  });
});
