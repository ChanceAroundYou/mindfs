import React from "react";
import { createRoot } from "react-dom/client";
import { I18nProvider } from "../../src/i18n";
import { errorService } from "../../src/services/net/error";
import { TaskCardRows } from "../../src/components/task/TaskCardRows";
import { WorkspaceBoard } from "../../src/components/workspace/WorkspaceBoard";
import { ProjectNavigation } from "../../src/layout/ProjectNavigation";
import { MainViewSwitcher } from "../../src/components/shell/MainViewSwitcher";
import { MobileNavigation } from "../../src/components/shell/MobileNavigation";
import "../../src/styles/tokens.css";
import "../../src/styles/shell.css";
import "../../src/styles/themeDark.css";
import "../../src/styles/themeMeadow.css";
import "../../src/styles/themeMoss.css";

const data = [
  ["MindFS", "home", "#346dce", "Project Router｜文档与图片附件验收", "跨节点会话进度同步"],
  ["AIS", "hasee-wsl", "#b55575", "背部重建｜确认五卡评估标准", "背部重建｜训练与盲测评估"],
  ["AIS", "pc-wsl", "#138064", "物理渲染基准"],
];
const projects = data.map(([rootId, nodeId, color, ...titles], i) => ({
  rootId, nodeId, rootName: rootId, color, key: nodeId+"::"+rootId,
  tasks: titles.map((name, j) => ({
    nodeId, root_id: rootId,
    task: { id: nodeId+j, name, task_number: 300+i*2+j, status: i===2 || j ? "running" : "pending",
      started_at: "2026-12-28", create_worktree: i !== 2, worktree_path: i === 0 ? "test" : "",
      worktree_built: i === 1, main_session_key: nodeId,
      ...(i === 0 && !j ? {last_error:"测试错误", latest_attention:{body:"测试告警", severity:"warning"},
        router_alert:{kind:"turn_stalled",count:2}, result_summary:"很长的结果".repeat(20)} : {}) },
  })),
}));
const recent = projects.map(({nodeId, rootId}, i) => ({
  nodeId, rootId, projectName: rootId, sessionKey: nodeId, taskId: "", visitedAt: new Date().toISOString(), session: { key: nodeId, session_key: nodeId, agent: "codex" },
  sessionTitle: ["前端修改", "背部重建皮肤样张评审", "场景渲染"][i],
}));
const activeSessions = [
  { nodeId: "hasee-wsl", rootId: "AIS", projectName: "AIS", sessionKey: "long-session", sessionTitle: "背部重建皮肤样张评审和后续验收", state: "running" as const },
  { nodeId: "pc-wsl", rootId: "AIS", projectName: "AIS", sessionKey: "awaiting-session", sessionTitle: "等待确认的会话", state: "awaiting" as const },
].map(item => ({ ...item, session: { key: item.sessionKey, session_key: item.sessionKey, agent: "codex", updated_at: new Date().toISOString() } }));
const record = (...args: unknown[]) => { document.body.dataset.target = JSON.stringify(args); };
const mobile = innerWidth < 768;
const navigation = {
  projects: projects.map(p => ({node: p.nodeId, nodeName:p.nodeId, root:p.rootId, name:p.rootName, color:p.color})),
  node:"home", choose: record, chat:(root:string,node:string)=>record("chat",root,node),
};
const tabs = { value:"workspace" as const, onChange:record };
errorService.subscribe(error => { document.body.dataset.notice = error.message; });
const example = projects[0].tasks[0].task;
createRoot(document.getElementById("root")!).render(<I18nProvider>{location.hash === "#board" ?
  <TaskCardRows task={example} onOpen={record} sessionKeys={[]} sessionByKey={{}} getNodeColor={()=>projects[0].color}
    onOpenSession={record} onMove={record} selected /> :
  <ProjectNavigation.Provider value={navigation}>
  <div style={{display:"flex",height:"100dvh",flexDirection:mobile?"column":"row",color:"var(--text-color)",fontFamily:"sans-serif"}}>
    {!mobile && <div style={{width:210,display:"flex",flexDirection:"column",borderRight:"1px solid var(--border-color)"}}>
      <div style={{flex:1,padding:16,lineHeight:2.6,fontSize:13}}>项目<br/>▸　MindFS<br/>▸　AIS · hasee-wsl<br/>▸　AIS · pc-wsl</div>
      <MainViewSwitcher {...tabs}/>
    </div>}
    <main style={{display:"flex",flexDirection:"column",flex:1,minHeight:0,minWidth:0,padding:14,gap:16}}>
      <strong>工作台</strong>
      <WorkspaceBoard board={{projects,unreachableNodes:[],loading:false,refresh:record}}
        recentSessions={recent} activeSessions={activeSessions} quickLaunchProjects={projects}
        onOpenSession={record} onOpenProject={record} onOpenTask={record}
        onCreateTask={record} onRefresh={record} onMove={record} sessionByKey={{}} />
    </main>
    {mobile && <MobileNavigation {...tabs}/>}
  </div>
</ProjectNavigation.Provider>}</I18nProvider>);
