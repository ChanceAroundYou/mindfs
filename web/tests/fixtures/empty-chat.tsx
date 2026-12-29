import React, { useState } from "react";
import { createRoot } from "react-dom/client";
import { SessionViewerHeader } from "../../src/components/session/SessionViewerHeader";
import { SessionMainContent } from "../../src/components/app/SessionMainContent";
import { ComposerTopChips } from "../../src/components/action/ComposerTopChips";
import { ProjectNavigation } from "../../src/layout/ProjectNavigation";
import { Breadcrumbs } from "../../src/components/file/Breadcrumbs";
import { MobileSidebarToggleContext, ViewHeader } from "../../src/layout/ViewHeader";
import { I18nProvider } from "../../src/i18n";

function App() {
  const [enabled, toggle] = useState(false);
  const fullName = "连续名称-" + "veryLongProjectName".repeat(3);
  const project = { root: "demo", node: "pc", name: "Demo project", nodeName: "PC" };
  const record = (root: string, node: string) => { document.body.dataset.target = root + "/" + node; };
  const phone = innerWidth < 600;
  return <ProjectNavigation.Provider value={{node:"pc", projects:[project, { ...project, root: "long", name: fullName }], chat:record, choose:()=>{}}}>
    <MobileSidebarToggleContext.Provider value={{isMobile:phone,leftOpen:false,rightOpen:false,
      leftLabel:"left",rightLabel:"right",toggle:()=>{}}}>
      <SessionViewerHeader rootId="AIS" menu={{}} history={{}} worktree={{}} displayName={"将 #313 修复合并到主分支 " + "long-title-".repeat(25)} />
      <SessionViewerHeader rootId="demo" displayName="短标题" />
      <SessionViewerHeader rootId="long" rootDisplayName={fullName} history={{}} worktree={{}} menu={{}}
        isDelegating displayName={"AIS 背部重建皮肤样张评审 ".repeat(6)} />
      <ViewHeader><Breadcrumbs root="long" path="" /></ViewHeader>
      <ViewHeader><Breadcrumbs root="long" path="deep/path/overlongfilename.txt" kind="file" /></ViewHeader>
      <SessionMainContent {...{mainView:"chat",currentRootId:"demo",getDisplayNodeColor:()=>null,
        actionHandlers:{open_dir:({root,nodeId}:any)=>record("files-"+root,nodeId)}, t:(key:string)=>key} as any} />
      <ComposerTopChips {...{currentRootId:"demo",currentRootIsGitRepo:true,mode:"chat",agent:"claude",
        isMobile:phone,accentHex:"#3976db",agentsVersion:0,codexRateLimitsRefreshToken:0,
        worktreeBranches:{branches:[]},worktreeBranchMode:"new",createWorktree:enabled,
        onToggleWorktree:()=>toggle(!enabled)} as any} />
    </MobileSidebarToggleContext.Provider>
  </ProjectNavigation.Provider>;
}
createRoot(document.getElementById("root")!).render(<I18nProvider><App /></I18nProvider>);
