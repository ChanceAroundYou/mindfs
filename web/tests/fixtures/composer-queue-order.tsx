import React, { useState } from "react";
import { createRoot } from "react-dom/client";
import { I18nProvider } from "../../src/i18n";
import { ActionBar } from "../../src/components/action/ActionBar";
import type { QueuedMessageInfo } from "../../src/components/action/actionTypes";

function Fixture() {
  const [items, setItems] = useState<QueuedMessageInfo[]>(Array.from({ length: 6 }, (_, index) => ({
    id: String(index), content: `待发送消息 ${index} ` + "长内容".repeat(10),
  })));
  return <I18nProvider><ActionBar status="connected" pendingPlanMode queuedMessages={items}
    onRemoveQueuedMessage={id => setItems(current => current.filter(item => item.id !== id))}
    onUpdateQueuedMessage={(id, content) => setItems(current => current.map(item => item.id === id ? { ...item, content } : item))}
    onSetPlanMode={() => {}} /></I18nProvider>;
}
createRoot(document.getElementById("root")!).render(<Fixture />);
