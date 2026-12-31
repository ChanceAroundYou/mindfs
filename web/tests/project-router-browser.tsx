import type { KanbanTask } from "../src/shared/taskTypes";
import { useState } from "react";
import { createRoot } from "react-dom/client";
import { I18nProvider } from "../src/i18n";
import { MobileNavigation } from "../src/components/shell/MobileNavigation";
import { ToastContainer } from "../src/components/shell/ToastContainer";
import { ActionBar } from "../src/components/action/ActionBar";
import { ProjectWorkspace } from "../src/components/task/ProjectWorkspace";
import { DefaultListView } from "../src/components/file/DefaultListView";
import { SessionViewerHeader } from "../src/components/session/SessionViewerHeader";
import { MobileSidebarToggleContext } from "../src/layout/ViewHeader";
import { ProjectNavigation } from "../src/layout/ProjectNavigation";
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
    agents: [{ name: "codex", default_model_id: "astra", supports_fast_service: true, default_fast_service: "on", models: [
      { id: "astra", name: "Astra", supportEffort: true, efforts: ["medium", "high", "persistent"] },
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
function OrdinaryChat() {
  const [model, setModel] = useState("astra");
  return (
    <div style={{ width: "100%", alignSelf: "end" }}>
      <ActionBar currentRootId="demo" status="connected"
        currentSession={{ key: "ordinary", type: "chat", name: "demo", agent: "codex", model, effort: "high", fast_service: "off" }}
        onSendMessage={(text, mode, agent, model, _, effort, fast_service) => {
          (window as any).writes.push({ text, mode, agent, model, effort, fast_service });
          // Session metadata echoes the resolved ID, even after clearing the override.
          setModel(model || (window as any).snapshot.agents[0].default_model_id);
        }} />
    </div>
  );
}

const mobile = innerWidth < 600;
const project = { root: "demo", name: "mindfs", node: "local", nodeName: "本地", color: "#f59e0b" };
const workspace = (
  <ProjectWorkspace root="demo" node="local" mobile={mobile} name="demo" rootColor={project.color}
    tasks={tasks as KanbanTask[]} counts={{ done: 1, total: 3 }}
    onOpenTask={task => { document.body.dataset.opened = task.id; (window as any).openCount++; }}>
    <div>测试看板</div>
  </ProjectWorkspace>
);
// Deliberately leave workspace's initial color unchanged to exercise live node recoloring.
function ThemeWorkspace() {
  const [color, changeColor] = useState(project.color);
  const [value, onChange] = useState<"board" | "workspace" | "files" | "chat">("board");
  Object.assign(window, { changeColor });
  return <ProjectNavigation.Provider value={{
    projects: [{ ...project, node: "other", color: "#3b82f6" }, { ...project, color }],
    node: project.node, choose() {}, chat() {},
  }}>
    <div style={{ display: "flex", flexDirection: "column", width: "100%" }}>
      {workspace}
      <MobileNavigation root={project.root} value={value} onChange={onChange} />
    </div>
  </ProjectNavigation.Provider>;
}
createRoot(document.getElementById("root")!).render(
  <I18nProvider>
    <ToastContainer />
    {location.search === "?theme" ? <ThemeWorkspace /> : location.search === "?ordinary" ? (
      <OrdinaryChat />
    ) : location.search === "?headers" ? (
      <ProjectNavigation.Provider value={{ projects: [project], node: project.node, choose: () => {}, chat: (root, node) => { document.body.dataset.chat = `${root}:${node}`; } }}>
        <MobileSidebarToggleContext.Provider value={{ isMobile: mobile, leftOpen: false, rightOpen: false,
          leftLabel: "left", rightLabel: "right", toggle: () => {} }}>
          <div className="mindfs-font-scale-region" style={{ display: "flex", flexDirection: "column", flex: 1, minWidth: 0 }}>
            <SessionViewerHeader rootId={project.root} rootDisplayName={project.name} rootColor={project.color} displayName="前端修改" />
            <DefaultListView root={project.root} rootColor={project.color} entries={[]} sortMode="name-asc"
              sortControlValue="name-asc" topContent={workspace} />
          </div>
        </MobileSidebarToggleContext.Provider>
      </ProjectNavigation.Provider>
    ) : workspace}
  </I18nProvider>,
);
