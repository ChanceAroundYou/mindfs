import { describe, expect, it } from "vitest";
import { ExitIcon } from "../src/components/common/ExitIcon";
import { NoWorktreeIcon } from "../src/components/common/NoWorktreeIcon";

describe("reusable frontend primitives", () => {
  it("keeps the exit icon decorative and at its standard size", () => {
    const icon = ExitIcon();
    expect(icon.type).toBe("svg");
    expect(icon.props).toMatchObject({ width: "18", height: "18", "aria-hidden": "true" });
  });

  it("keeps the no-worktree marker decorative and honors its requested size", () => {
    const defaultIcon = NoWorktreeIcon({});
    const sizedIcon = NoWorktreeIcon({ size: 12 });
    expect(defaultIcon.props).toMatchObject({ width: 8, height: 8, "aria-hidden": "true" });
    expect(sizedIcon.props).toMatchObject({ width: 12, height: 12, "aria-hidden": "true" });
  });
});
