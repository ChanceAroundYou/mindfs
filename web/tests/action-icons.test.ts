import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { BoardIcon, CloseIcon, CopyIcon, EditIcon, PlusIcon, TrashIcon } from "../src/components/common/ActionIcons";

describe("shared action icons", () => {
  it("exports the common action shapes with size and color overrides", () => {
    for (const Icon of [BoardIcon, TrashIcon, PlusIcon, EditIcon, BoardIcon, CloseIcon, CopyIcon]) {
      const html = renderToStaticMarkup(React.createElement(Icon, { size: 13, color: "rebeccapurple" }));
      expect(html).toContain('width="13"');
      expect(html).toContain('height="13"');
      expect(html).toContain("color:rebeccapurple");
      expect(html).toContain('aria-hidden="true"');
    }
  });

  it("lets style override the color prop", () => {
    const html = renderToStaticMarkup(
      React.createElement(TrashIcon, { color: "red", style: { color: "blue", opacity: 0.5 } }),
    );
    expect(html).toContain("color:blue");
    expect(html).toContain("opacity:0.5");
    expect(html).not.toContain("color:red");
  });
});
