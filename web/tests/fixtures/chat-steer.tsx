import { overlaySteers, isSteerPreview } from "../../src/services/session/sessionSteerOverlay";
import { projectSteerTimeline } from "../../src/hooks/sessionSteerProjection";
import type { QueuedUserMessage } from "../../src/shared/sessionTypes";
import React, { useState } from "react";
import { createRoot } from "react-dom/client";
import { I18nProvider } from "../../src/i18n";
import { QueuedMessagesList } from "../../src/components/action/QueuedMessagesList";
import { mergeConfirmedSteer } from "../../src/services/session/sessionSteerResult";
import { blocksTextContent } from "../../src/hooks/sessionBlocks";
import type { QueuedMessageInfo } from "../../src/components/action/actionTypes";

function Fixture() {
  const [queue, setQueue] = useState<QueuedMessageInfo[]>([{ id: "q", content: "queued content", steer_token: "server-token" }]);
  const [failUpdate, setFailUpdate] = useState(false);
  const [blocks, setBlocks] = useState({ "1": [{ seq: 1, pos: 0, type: "text", text: "original " }, { seq: 1, pos: 1, type: "text", text: "message" }] });
  const event = { rootId: "root", sessionKey: "session", queueId: "q", userSeq: 1, mindfsId: "m", content: "queued content" };
  const rows = [{ seq: 1, role: "user", mindfs_id: "m" }];
  const preview = overlaySteers(blocks, rows, queue as QueuedUserMessage[]);
  const timeline = projectSteerTimeline([
    { id: "initial", seq: 1, type: "user_text", content: "original" },
    { id: "answer", type: "assistant_text", content: "之前😀之后" },
  ], rows, preview);
  return <I18nProvider>
    <div id="timeline">{timeline.map(item => <span key={item.id} data-row={item.id}>{"content" in item ? item.content : ""}</span>)}</div>
    <button id="agy" onClick={() => setQueue([{id:"q",content:"queued content",steer_state:"sent",steer_mode:"agy_prompt",
      steer_placement:{user_seq:1,mindfs_id:"m",kind:"assistant_text",offset:4}} as QueuedUserMessage])}>AGY</button>
    <button id="agy-receipt" onClick={() => {
      setBlocks(prev => mergeConfirmedSteer(prev, rows, {...event,status:"agy_sent",anchorKind:"assistant_text",anchorOffset:4}) as typeof blocks);
      setQueue([]);
    }}>AGY receipt</button><div id="message" style={{ whiteSpace: "pre-wrap" }}>{blocksTextContent(blocks["1"])}</div><QueuedMessagesList queuedMessages={queue.filter(item => !isSteerPreview(item as QueuedUserMessage))} accentColorRaw="#888" isMobile={window.innerWidth < 600}
    onRemove={id => setQueue(items => items.filter(item => item.id !== id))} onUpdate={async (id, content) => { if (failUpdate) throw new Error("update failed"); setQueue(items => items.map(item => item.id === id ? { ...item, content } : item)); }} onSendNow={() => {}}
    onSteer={() => setQueue(items => items.map(item => ({ ...item, steer_token: undefined, steer_state: "sending" })))} />
    <button id="long" onClick={() => setQueue([{ id: "q", content: "VeryLongUnbrokenQueuedMessage".repeat(8), steer_token: "server-token" }])}>long</button>
    <button id="many" onClick={() => setQueue(Array.from({ length: 5 }, (_, index) => ({ id: `q${index}`, content: index === 2 ? "很长的中文排队消息".repeat(10) : `queued item ${index} `.repeat(9), ...(index === 0 ? { steer_token: "first-token" } : {}) })))}>many</button>
    <button id="fail-update" onClick={() => setFailUpdate(true)}>fail update</button>
    <button id="allow-update" onClick={() => setFailUpdate(false)}>allow update</button>
    <button id="batch" onClick={() => setQueue([{ id: "q", content: "queued content", steer_token: "batch-token", steer_mode: "tool_batch", agent: "claude" }])}>batch</button>
    <button id="unsupported" onClick={() => setQueue([{ id: "q", content: "queued content" }])}>unsupported</button>
    <button id="sent" onClick={() => setQueue([{ id: "q", content: "queued content", steer_state: "sent", steer_mode: "tool_batch" }])}>sent</button>
    <button id="confirm" onClick={() => { setBlocks(prev => mergeConfirmedSteer(prev, rows, event) as typeof blocks); setQueue([]); }}>ack</button>
    <button id="unknown" onClick={() => setQueue([{ id: "q", content: "queued content", steer_state: "unknown" }])}>unknown</button>
  </I18nProvider>;
}
createRoot(document.getElementById("root")!).render(<Fixture />);
