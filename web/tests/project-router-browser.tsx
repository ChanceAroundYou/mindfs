import type { KanbanTask } from "../src/shared/taskTypes";
import { createRoot } from "react-dom/client";
import { I18nProvider } from "../src/i18n";
import { ProjectWorkspace } from "../src/components/task/ProjectWorkspace";
import "../src/index.css";

const tasks = [
  { id: "a", name: "核对附件", task_number: 304, create_worktree: true, worktree_path: "feature", status: "running" },
  { id: "b", name: "确认基线", task_number: 300, runflow_id: "run-b", status: "running", pending_approval: { id: "decision" } },
  { id: "c", name: "迁移测试", task_number: 298, create_worktree: true, worktree_built: true, status: "success" },
  { id: "d", name: "已归档", status: "success", archived_at: "2026-12-27" },
  { id: "a", name: "异节点同号", status: "success", _nodeId: "other" },
  { id: "e", name: "异项目", status: "pending", root_id: "other" },
].map(task => ({ root_id: "demo", project_managed: true, _nodeId: "local", ...task }));

Object.assign(window, {
  writes: [], openCount: 0,
  snapshot: {
    root_id: "demo", project_id: "p1", session_key: "s1", token: "v1", version: 1,
    managed_tasks: [{ task_id: "b", review: { run_id: "run-b", state: "review_not_passed" } }],
    goal: "交付核验", stage: "并行验收", roadmap: "建卡 → 复核 → 验收",
    model: "codex astra", effort: "high", enabled: true, ready: true,
    agents: [{ name: "codex", default_model_id: "astra", models: [
      { id: "astra", name: "Astra", supportEffort: true, efforts: ["medium", "high"] },
      { id: "other", name: "Other", supportEffort: true, efforts: ["medium", "high"] },
    ] }],
    stop_message_id: "m3",
    messages: [
      { id: "m1", seq: 1, state: "processed", body: "开始执行", answer: "已核实启动 run-one，仍需验收。" },
      { id: "m2", seq: 2, state: "unverified", body: "" },
      { id: "m3", seq: 3, state: "consumed", body: "进度如何" },
    ],
  },
});
createRoot(document.getElementById("root")!).render(
  <I18nProvider>
    <ProjectWorkspace root="demo" node="local" mobile={innerWidth < 600} name="demo"
      tasks={tasks as KanbanTask[]} counts={{ done: 1, total: 3 }}
      onOpenTask={task => { document.body.dataset.opened = task.id; (window as any).openCount++; }}>
      <div>测试看板</div>
    </ProjectWorkspace>
  </I18nProvider>,
);
