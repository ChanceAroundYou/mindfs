import React, { useState } from "react";
import { createRoot } from "react-dom/client";
import { I18nProvider } from "../../src/i18n";
import { TaskMessageInput } from "../../src/components/task/TaskMessageInput";
import { RunImmediatelyControl } from "../../src/components/task/RunImmediatelyControl";
import type { WorkflowChoice } from "../../src/shared/taskComments";
import type { ComposerAttachment } from "../../src/shared/uploadTypes";

function Fixture() {
  const [body, setBody] = useState("");
  const [choice, setChoice] = useState<WorkflowChoice>("empty");
  const [version, setVersion] = useState("");
  const [attachments, setAttachments] = useState<ComposerAttachment[]>([]);
  const [history, setHistory] = useState<{ body: string; files: string[]; choice: string; version: string }[]>([]);
  const [reset, setReset] = useState(0);
  const [startImmediately, setStartImmediately] = useState(true);
  return <I18nProvider><div style={{ padding: 16, maxWidth: 700 }}>
    <div data-testid="fixture-history">{history.map((row, i) => <div key={i}>{JSON.stringify(row)}</div>)}</div>
    <RunImmediatelyControl active={startImmediately} onToggle={setStartImmediately} />
    <button type="button" data-testid="fixture-pick-original-version" onClick={() => { setChoice("specified"); setVersion("fixture-flow:v7"); }}>Fixture workflow v7</button>
    <TaskMessageInput rootId="fixture" body={body} onBodyChange={setBody} choice={choice} versionId={version}
      onWorkflowChange={(next, ref) => { setChoice(next); setVersion(ref); }} attachments={attachments}
      onAttachFiles={files => setAttachments(files.map((file, i) => ({ id: String(i), file, isImage: false })))}
      onRemoveAttachment={id => setAttachments(items => items.filter(item => item.id !== id))} resetKey={reset}
      onSend={text => { setHistory(items => [...items, { body: text, files: attachments.map(item => item.file.name), choice, version, startImmediately }]); setBody(""); setAttachments([]); setReset(n => n + 1); }} />
  </div></I18nProvider>;
}
createRoot(document.getElementById("root")!).render(<Fixture />);
