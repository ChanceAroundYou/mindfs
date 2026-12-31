import React from "react";
import { createRoot } from "react-dom/client";
import { I18nProvider } from "../../src/i18n";
import { ActionBar } from "../../src/components/action/ActionBar";

createRoot(document.getElementById("root")!).render(
  <I18nProvider>
    <div data-chat-drop-scope>
      <section data-chat-drop-target data-testid="conversation" style={{ position: "relative", minHeight: 200 }}>
        <p>Conversation</p>
      </section>
      <ActionBar status="connected" currentRootId="composer-desktop" inputHistory={["older", "newer"]} />
      <section data-chat-drop-scope data-chat-drop-target data-testid="other-conversation" style={{ position: "relative" }}>
        <ActionBar status="connected" currentRootId="composer-other" inputHistory={[]} />
      </section>
    </div>
  </I18nProvider>,
);
