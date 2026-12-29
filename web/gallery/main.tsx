import React, { useState } from "react";
import { createRoot } from "react-dom/client";
import { I18nProvider } from "../src/i18n";
import { Button, IconButton } from "../src/components/common/Button";
import { CloseIcon, EditIcon, PlusIcon, TrashIcon } from "../src/components/common/ActionIcons";
import { Select } from "../src/components/common/Select";
import { SessionWorktreeTag } from "../src/components/session/SessionWorktreeTag";
import { AgentStatusChip } from "../src/components/agent/AgentStatusChip";
import { TaskComposerControls } from "../src/components/task/TaskComposerControls";
import { AgentStatusDialog } from "../src/components/agent/AgentStatusDialog";
import { ProviderModelSelect } from "../src/components/agent/ProviderModelSelect";
import { ModeSelector, type SessionMode } from "../src/components/agent/ModeSelector";
import { ProjectNavigation } from "../src/layout/ProjectNavigation";
import { ProjectChatBadge } from "../src/layout/ProjectChatBadge";
import { Breadcrumbs } from "../src/components/file/Breadcrumbs";
import { TaskCardRows } from "../src/components/task/TaskCardRows";
import { WorkspaceTaskRow } from "../src/components/workspace/WorkspaceTaskRow";
import { ManagedTaskList } from "../src/components/task/ManagedTaskList";
import { MarkdownViewer } from "../src/components/common/MarkdownViewer";
import { deferredView } from "../src/components/common/deferredView";
import type { KanbanTask } from "../src/shared/taskTypes";
import "../src/styles/tokens.css";
import "../src/styles/themeDark.css";
import "../src/styles/themeMeadow.css";
import "../src/styles/themeMoss.css";
import "../src/styles/buttons.css";
import "../src/styles/markdown.css";
import "../src/components/task/projectWorkspace.css";
import "./style.css";

const themes = ["light", "dark", "meadow", "moss"];
const tasks = ["整理测试用例", "复核跨节点消息顺序", "移动端会话回归"].map((name,i) => ({
  id: 'demo-'+i, name, root_id: "ui", _nodeId: "local", task_number: 31+i,
  status: ["pending","running","success"][i], project_managed: true,
  create_worktree: i !== 0, worktree_built: i !== 0, worktree_path: i===1 ? "feature/ui" : "",
})) as KanbanTask[];
const projects = [
  {name:"界面验证",root:"ui",node:"local",nodeName:"本地",color:"#2682db"},
  {name:"界面验证 · 长项目名与跨节点展示",root:"ui",node:"remote",nodeName:"备用",color:"#168571"},
];
const DemoCanvas = deferredView("WorkflowCanvas", () => import("../src/components/task/WorkflowCanvas").then(m => m.WorkflowCanvas));

function Gallery() {
  const [theme, setTheme] = useState("light");
  const [mode, setMode] = useState<SessionMode>("chat");
  const [model, setModel] = useState("Standard");
  const [notice,setNotice] = useState("本地示例");
  const [open,setOpen] = useState(false);
  const [canvas,setCanvas] = useState(false);
  const [project,setProject] = useState(projects[0]);
  const nav = {projects,node:project.node,choose:({root,node}:{root:string,node:string})=>setProject(projects.find(p=>p.node===node && p.root===root)!),chat:()=>setNotice("项目主控")};
  const actions = {sessionByKey:{},onOpenSession:()=>setNotice("会话"),onMove:(task:KanbanTask)=>setNotice(task.name || "")};
  return <ProjectNavigation.Provider value={nav}>
    <main className="ui-gallery">
      <header><strong>MindFS / 组件预览</strong><output>{notice}</output></header>
      <nav>{themes.map(t=><Button key={t} aria-pressed={theme===t} variant={theme===t?"primary":"ghost"}
        onClick={()=>{document.documentElement.dataset.theme=t;setTheme(t);}}>{t}</Button>)}</nav>
      <section><h2>操作与反馈</h2>
        <div className="samples">
          <Button icon={<PlusIcon/>} variant="primary" onClick={()=>setOpen(true)}>查看详情</Button>
          <Button disabled>保存</Button><Button variant="danger" onClick={()=>setNotice("取消")}>取消</Button>
          <IconButton icon={<EditIcon/>} label="编辑" onClick={()=>setNotice("编辑")}/>
          <IconButton icon={<TrashIcon/>} label="删除" onClick={()=>setNotice("删除")}/>
          <IconButton icon={<CloseIcon/>} label="关闭" onClick={()=>setNotice("关闭")}/>
        </div>
        <div className="samples">{["ok","warn","bad"].map((tone,i)=><span key={tone} data-tone={tone}
          style={{color:`var(--status-${tone}-text)`}}>{["完成","等待确认","请求失败"][i]}</span>)}</div>
      </section>
      <section><h2>项目与路径</h2>
        <Breadcrumbs root={project.root} rootDisplayName={project.name} rootColor={project.color} path="src/styles" onPathClick={setNotice}/>
        <ProjectChatBadge rootId={project.root} rootDisplayName={project.name} rootColor={project.color} nodeId={project.node}/>
      </section>
      <section><h2>会话与设置</h2>
        <div className="samples">
          <span data-gallery="session-worktree"><SessionWorktreeTag worktreeActive /></span>
          <AgentStatusChip tone="saving" onClick={()=>setOpen(true)}>请求缩减 32K</AgentStatusChip>
          <AgentStatusChip tone="warning" onClick={()=>setOpen(true)}>请求缩减 57.3K</AgentStatusChip>
          <TaskComposerControls choice="empty" versionId="" menuPlacement="top" agent="" model="" mode="" fastService="" effort="" longContext={false} onWorkflowChange={()=>{}}/>
          <ModeSelector mode={mode} onModeChange={setMode} viewportMenu/>
          <ProviderModelSelect models={["Standard","Extended"]} value={model} label="模型" onChange={setModel}/>
          <Select value={model} options={["Standard","Extended"].map(value=>({value,label:value}))}
            ariaLabel="配置" onChange={setModel} size="panel"/>
        </div>
        <MarkdownViewer content="**会话正文** · 支持 `inline code` 和列表。"/>
      </section>
      <section><h2>看板</h2><div className="cards">{tasks.map(task=>
        <TaskCardRows key={task.id} task={task} onOpen={()=>setNotice(task.name || "")} sessionKeys={[]} getNodeColor={()=>project.color} {...actions}/>
      )}</div></section>
      <section><h2>工作台</h2><div className="cards">{tasks.map(task=>
        <WorkspaceTaskRow key={task.id} item={{task,root_name:project.name,root_id:"ui",nodeId:"local"}} color={project.color}
          projectName={project.name} onOpenTask={()=>setNotice(task.name || "")} {...actions}/>
      )}</div></section>
      <section className="pr-workspace"><h2>项目主控</h2>
        <ManagedTaskList managedTasks={undefined} root="ui" node="local" tasks={tasks} onOpenTask={task=>setNotice(task.name || "")}/>
      </section>
      <section><h2>工作流</h2>
        <Button onClick={()=>setCanvas(!canvas)}>切换画布</Button>
        {canvas && <div style={{height:360,display:"flex"}}><DemoCanvas draftId="gallery" graph={{nodes:[],edges:[]}} onChange={()=>{}} readOnly/></div>}
      </section>
      {open && <AgentStatusDialog titleId="preview" width={390} onClose={()=>setOpen(false)}>
        <h2 id="preview">运行详情</h2><Button onClick={()=>setOpen(false)}>关闭</Button>
      </AgentStatusDialog>}
    </main>
  </ProjectNavigation.Provider>;
}
createRoot(document.getElementById("gallery")!).render(<I18nProvider><Gallery/></I18nProvider>);
