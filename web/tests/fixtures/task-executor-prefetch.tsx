import React, { useState } from "react";
import { createRoot } from "react-dom/client";
import { useRunViewEntry } from "../../src/components/task/useRunViewEntry";
import { currentTaskExecutors } from "../../src/components/task/taskExecutors";
import { bootstrapService } from "../../src/services/net/bootstrap";
import type { KanbanTask } from "../../src/shared/taskTypes";

function Fixture() {
  const [open, setOpen] = useState(false);
  const [taskId, setTaskId] = useState("task-a");
  const [refresh, setRefresh] = useState("1");
  const view = useRunViewEntry("root", taskId, "node", refresh, open, true);
  const key = JSON.stringify(["root", taskId, "node", refresh, view.runId]);
  const task = { id: taskId, root_id: "root", status: "running" } as KanbanTask;
  const executors = view.engineReady && view.runsKey === key && view.runs
    ? currentTaskExecutors(task, view.runId, view.runs) : [];
  return <>
    <button id="toggle" onClick={() => setOpen(x => !x)}>toggle</button>
    <button id="switch" onClick={() => setTaskId("task-b")}>switch</button>
    <button id="refresh" onClick={() => setRefresh("2")}>refresh</button>
    <div id="executor">{executors.map(x => x.agent).join(",") || "unknown"}</div>
  </>;
}
void bootstrapService.start().then(() => createRoot(document.getElementById("root")!).render(<Fixture />));
