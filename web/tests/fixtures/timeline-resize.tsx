import React, { useRef } from "react";
import { createRoot } from "react-dom/client";
import { useSessionTimelineVirtualizer } from "../../src/components/session/useSessionTimelineVirtualizer";

const timeline = Array.from({length: 90}, (_, index) => ({
  id: String(index), type: "assistant_text" as const, content: "row " + index,
}));
function Timeline() {
  const scrollRef = useRef<HTMLDivElement>(null);
  const { virtual } = useSessionTimelineVirtualizer({
    timeline, timelineItemMeta: timeline.map(() => ({ userIndex: 1 })), scrollRef, sessionKey: "resize",
  });
  return <div id="scroll" ref={scrollRef} style={{ overflowY: "auto", height: 500 }}>
    <div style={{ position: "relative", height: virtual!.totalSize, overflowAnchor: "none" }}>
      {virtual!.items.map(row => <div key={row.key} data-index={row.index} ref={virtual!.measureElement}
        style={{ position: "absolute", top: 0, transform: `translateY(${row.start}px)`, width: "100%" }}>
        <div style={{ height: 160 }}>{timeline[row.index].content}</div>
      </div>)}
    </div>
  </div>;
}
createRoot(document.getElementById("root")!).render(<Timeline />);

import { MarkdownImage } from "../../src/components/common/MarkdownImage";
import { I18nProvider } from "../../src/i18n";
const preview = createRoot(document.getElementById("preview")!);
function display(version: number) {
  preview.render(<I18nProvider><MarkdownImage key={version} root="r" src="demo.png" alt="preview" /></I18nProvider>);
}
display(0);
document.addEventListener("remount", () => display(1));
