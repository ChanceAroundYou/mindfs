import { renderToStaticMarkup } from "react-dom/server";
import React from "react";
import { describe, expect, it } from "vitest";
import { AgentIcon } from "../src/components/agent/AgentIcon";

describe("AgentIcon sizing", () => {
  it("maps the size prop to both dimensions", () => {
    const html = renderToStaticMarkup(React.createElement(AgentIcon, { agentName: "Scheduled agent", size: 14 }));
    expect(html).toContain("width:14px");
    expect(html).toContain("height:14px");
  });

  it("keeps explicit style dimensions ahead of size", () => {
    const html = renderToStaticMarkup(React.createElement(AgentIcon, {
      agentName: "Scheduled agent",
      size: 14,
      style: { width: 12, height: 10 },
    }));
    expect(html).toContain("width:12px");
    expect(html).toContain("height:10px");
    expect(html).not.toContain("width:14px");
  });
});
