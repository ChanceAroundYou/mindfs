import React, { useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { bootstrapService } from "../../src/services/net/bootstrap";
import { I18nProvider } from "../../src/i18n";
import { ProjectNavigation, ProjectPicker } from "../../src/layout/ProjectNavigation";
import { SessionViewerHeader } from "../../src/components/session/SessionViewerHeader";
import { MobileNavigation } from "../../src/components/shell/MobileNavigation";
import { useRouterMode } from "../../src/hooks/useRouterMode";
import { useProjectNavigation, recordTask } from "../../src/app/useProjectNavigation";
import { useAppWorkspaceActions } from "../../src/app/useAppWorkspaceActions";
import { readURLState, type MainViewMode } from "../../src/shared/navigationURL";
import { installBackNavigation, navigateURLState, updateNavigationIndex } from "../../src/services/platform/backNavigation";
import "../../src/styles/shell.css";

function Board({ node }: { node: string }) {
  const { selected, setSelected } = useRouterMode("AIS", node);
  return <>
    <ProjectPicker root="AIS">AIS</ProjectPicker>
    <button onClick={() => setSelected("chat")}>Router</button>
    <output>{selected || "board"}</output>
  </>;
}
function Screen() {
  const [view, setView] = useState<MainViewMode>("chat");
  const [node, setNode] = useState("pc");
  const [task, setTask] = useState("");
  const [details, setDetails] = useState<Record<string, any>>({ t: { task: { id:"t",root_id:"AIS",_nodeId:"pc" } } });
  const ref = useRef({open_dir: async ({nodeId}: any) => setNode(nodeId)});
  const viewActions = useAppWorkspaceActions({ actionHandlersRef: ref, getNodeIdForRoot: () => node, switchMainView: setView } as any);
  const options = ["pc", "hasee"].map(id => ({value: id+"::AIS",label: "AIS · "+id}));
  const navigation = useProjectNavigation({
    state: { currentRootId: "AIS", mainView: view, currentRootNodeId: node, taskCreateProjectOptions: options,
      rootEntries: [], setSelectedKanbanTaskId: setTask, taskDetailsById: details,
      bootstrapState: { phase: "ready" },
      applyTaskDetails: (_: string, rows: any[]) => setDetails(prev => ({ ...prev, [rows[0].task.id]: rows[0] })) },
    view: viewActions, domain: {actionHandlers:ref.current},
  } as any);
  useEffect(() => {
    const cleanup = installBackNavigation();
    function restore(event: PopStateEvent) {
      if (!updateNavigationIndex(event)) return;
      const state = readURLState();
      setView(state.view || "chat"); setNode(state.node || "pc");
      window.dispatchEvent(new CustomEvent("mindfs:navigation-restore",{detail:state}));
    }
    window.addEventListener("popstate",restore);
    return () => { cleanup(); window.removeEventListener("popstate",restore); };
  },[]);
  const go = (next:MainViewMode) => {
    navigateURLState({root:"AIS",node,file:"",view:next,cursor:0,pluginQuery:{},session:next==="chat"?"s":""});
    setTask(""); setView(next);
  };
  return <ProjectNavigation.Provider value={navigation}>
    <div id="route">{[node,view,task].join("/")}</div>
    {details[task]?.events?.[0] && <div id="result">{details[task].events[0].id}</div>}
    {view==="chat" ? <SessionViewerHeader rootId="AIS" nodeId={node} displayName="Review" /> :
      view==="board" && <Board key={node} node={node} />}
    <button id="task" onClick={()=>{recordTask("t","AIS",node); setTask("t");}}>Task</button>
    <MobileNavigation value={view} onChange={go}/>
  </ProjectNavigation.Provider>;
}
void bootstrapService.start();
createRoot(document.getElementById("root")!).render(<I18nProvider><Screen/></I18nProvider>);
