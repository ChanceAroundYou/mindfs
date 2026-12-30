import { ProjectNavigation } from "../layout/ProjectNavigation";
import { MobileNavigation } from "../components/shell/MobileNavigation";
import { recordTask, useProjectNavigation } from "./useProjectNavigation";
/**
 * App 的根视图组合：外壳 + 全局浮层（任务内联编辑 / 任务会话错误 /
 * 定时任务 / Toast / DialogHost）。
 *
 * 见 docs/plans/app-tsx-under-1000.md。原先这整段 JSX 直接写在 `App()` 的 return 里，
 * 是 App.tsx 冲到 4182 行的主因；现在整段搬到这里，`App()` 只负责把四层聚合 hook
 * 的返回值展开进来。
 *
 * props 类型由四层 hook 的返回值交集推导，不手写 200 多个字段 ——
 * 新增/删除返回值时这里不会漏。四层返回值之间没有同名属性（已用 tsc 实测），
 * 所以交集不会退化成 never。
 */
import { reportError } from "../services/net/error";
import {
  fetchFile,
  fetchEditableFile,
  saveTextFile,
  clearFileCacheForRoot,
  clearFileMemoryCacheForView,
  getCachedFile,
  type FilePayload,
} from "../services/file";
import { copyText } from "../platform/clipboard";
import { AppShell } from "../layout/AppShell";
import { ControlSyncProvider } from "./ControlSyncProvider";
import { fetchTaskDetails } from "../services/tasks";
import { PendingAsksProvider } from "./PendingAsksContext";
import { ApkUpdatePrompt } from "../components/app/ApkUpdatePrompt";
import { SyncConflictPanel } from "../components/app/SyncConflictPanel";
import { SessionMaintenancePanel } from "../components/session/SessionMaintenancePanel";
import { ToastContainer } from "../components/shell/ToastContainer";
import { DialogHost } from "../components/shell/DialogHost";
import { BottomSheet } from "../components/shell/BottomSheet";
import { ScheduledAgentTaskDialog } from "../components/task/ScheduledAgentTaskDialog";
import { PanelShell } from "../components/shell/PanelShell";
import { composerInputStyle } from "../components/action/composerStyles";
import { getDirectorySortKey, normalizeComparableRootPath, normalizeTreeResponse, unscopedRootId } from "../app/appUtils";
import { hasSessionExchanges, isSessionShownInMain, isTopLevelSessionItem, normalizeMode, relatedFileSelectionKey, sessionInputHistory, shouldAutoSelectNewSession, toSessionItem } from "../app/appSession";
import { accountScopedKey, loadGitDiffSideBySide, loadLastRootId, loadLastRootNodeId, loadMobileEnterKeySends, loadPersistedFileScrollPositions, loadPersistedPluginQuery, loadSidebarsSwapped, loadTaskCreateWorktreePreference, persistFileScrollPositions, persistPluginQuery, removeLocalStorageByPrefix, saveTaskCreateWorktreePreference } from "../app/appStorage";
import { firstTaskInputFromDetail, isTerminalKanbanTask, normalizeFastService, parseTaskSessionErrorDetails, parseTaskSessionErrorMessage, taskSessionKeysFromDetail, taskStatusLabel } from "../app/appTask";
import { CheckIconSmall, PlusSmallIcon } from "../components/task/taskIcons";
import { RunSessionsContext } from "../components/task/NodeSettings";
import { TaskDetailPanelGate } from "../components/app/TaskDetailPanelGate";
import { TaskInlineEditPanel } from "../components/app/TaskInlineEditPanel";
import { AppActionBar } from "../components/app/AppActionBar";
import { SessionPane } from "../components/app/SessionPane";
import { renderRootSlashCommandResult } from "../app/renderRootSlashCommandResultHelpers";
import type { useAppStateLayer } from "./useAppStateLayer";
import type { useAppSessionLayer } from "./useAppSessionLayer";
import type { useAppDomainLayer } from "./useAppDomainLayer";

import { deferredView } from "../components/common/deferredView";

const SessionSheet = deferredView("SessionSheet", () =>
  import("../components/app/SessionSheet").then((module) => module.SessionSheet),
);
const FileTreePanel = deferredView("FileTreePanel", () =>
  import("../components/app/FileTreePanel").then((module) => module.FileTreePanel),
);
import type { useAppViewComposition } from "./useAppViewComposition";

/**
 * 直接 props 只有五个：App 自己的 `onGoHome` 和四个域包。
 *
 * 原先这里是四层返回类型的交叉（实测 495 个字段）：任何一层加一个字段，AppRootView
 * 的契约就自己变宽，谁在用哪一层完全看不出来。按域传入后，下面四段解构必须点名
 * `state` / `session` / `domain` / `view`，层的贡献逐段可见；预算由
 * web/tests/app-root-view-props-budget.test.mjs 钉住（≤100）。
 */
export type AppRootViewProps = {
  onGoHome?: () => void;
  state: ReturnType<typeof useAppStateLayer>;
  session: ReturnType<typeof useAppSessionLayer>;
  domain: ReturnType<typeof useAppDomainLayer>;
  view: ReturnType<typeof useAppViewComposition>;
};

export function AppRootView(props: AppRootViewProps) {
  const navigation = useProjectNavigation(props);
  // App 自己的 prop，不来自任何一层
  const { onGoHome, state, session, domain, view } = props;

  // useAppStateLayer 返回值中本组件用到的部分
  const {
    agentConfigSwitchRequest, agentsVersion, applyTaskDetails, applyTaskInlineCandidate,
    appendTaskInlineAttachments,
    attachedFileContext, availableAgents, bootstrapState, closeTaskEditDialog,
    codexRateLimitsRefreshToken, copiedSlashCommandKeys, currentDirectorySortMode, currentDirectorySortOverride,
    currentFileEditing, currentMainContentView, currentRootDisplayName, currentRootId,
    currentRootIdRef, currentRootNodeId, currentSession, directoryUploadAbortRef,
    directoryUploadProgress, drawerLoadingSessionByRoot, drawerOpenByRootRef, drawerScrollRef,
    dropKanbanTask,
    editDraftRequest, entriesByPath, expanded, file,
    fileEditStore, fileRef, fileScrollPositionsRef, fontSizePreferences,
    getDisplayNodeColor, getNodeIdForRoot, getRootDisplayName, gitDiff,
    gitDiffSideBySide, handleTaskInlineAttachmentChange,
    interactionModeRef, isDrawerOpen, isLeftOpen, isMobile,
    isRightOpen, mainDirectoryError, mainView, mainViewRef,
    managedRootByIdRef, managedRootByKeyRef, mobileEnterKeySends, pendingPlanMode,
    pluginBypass, pluginContentRef, pluginLoading, projectTreeTab,
    refreshGitStatus, removeTaskInlineAttachment, rootEntries, saveTaskInlineEdit,
    scheduledAgentDialogOpen, scopedRootKey, selectedDir, selectedDirKey,
    selectedDirRef, selectedKanbanTaskId, selectedSession, sendShortcut,
    setCodexRateLimitsRefreshToken, setCopiedSlashCommandKeys, setDirectorySortOverrides, setDrawerOpenForRoot,
    setEntriesByPath, setFile,
    setFontSizePreferences, setGitDiffSideBySide, setInteractionMode, setIsLeftOpen,
    setIsRightOpen, setMobileEnterKeySends,
    setPluginBypass, setProjectTreeTab, setScheduledAgentDialogOpen, setSelectedKanbanTaskId,
    setSendShortcut, setSidebarsSwapped, setTaskInlineActiveToken, setTaskInlineCandidateIndex,
    setTaskInlineCandidates, setTaskInlineEdit,
    setTreeSortMode, showHiddenFiles, showSessionPane,
    sidebarsSwapped, slashCopyResetTimersRef, status, switchMainView,
    switchTaskInlineEditProject, t, taskCreateProjectOptions, taskDetailsById,
    taskInlineActiveToken, taskInlineAttachmentInputRef, taskInlineCandidateIndex, taskInlineCandidateItemRefs,
    taskInlineCandidates, taskInlineEdit, taskInlineEditorRef,
    taskInlineSaving, taskInlineUploadAbortRef, taskInlineUploadProgress,
    taskWorktreeBranches,
    taskWorktreeBranchesLoading,
    taskWorktreeBranchError,
    treeSortMode, workspaceOpen,
  } = state;
  // useAppSessionLayer 返回值中本组件用到的部分
  const {
    handleCancelCurrentTurn, handleCreateBlankFile, handleCreateFolder, handleForkAgentMessage, handleNewSession,
    handleRestartAgent, handleRunAgentLifecycleCommand, handleSelectSession,
    handleSendMessage, handleSetPlanMode, handleStartUpdate, handleTreeUpload,
    refreshTreeDir,
  } = session;
  // useAppDomainLayer 返回值中本组件用到的部分
  const {
    actionBarInputHistory, actionBarQueuedMessages, actionBarSession, actionHandlers,
    canOpenSessionDrawer, creatingRootBusy, creatingRootKind, creatingRootName,
    detachedBoundSession, gitFileStatsByPath, handleClearFileContext, handleCreateRootCancel,
    handleCreateRootStart, handleCreateRootSubmit, handleDirectoryPathClick, handleDisablePendingPlugins,
    handleFileViewerFileClick, handleFileViewerPathClick, handleGitDiffPathClick, handleOpenProjectAdd,
    handleOpenWorktreeLocation, handleRemoveCurrentRoot, handleRemoveCurrentWorktree, handleRemoveQueuedMessage,
    handleRenameCurrentRoot, handleRequestFileContext, handleSendQueuedMessageNow, handleSteerQueuedMessage, handleSessionChipClick,
    handleSwitchWorktreeStart, handleTaskSessionDrawerOpen, handleTrustPendingPlugins, handleUpdateQueuedMessage,
    handleViewerSelectionChange, matchedPlugin, pluginHandlers, pluginRender,
    pluginRendererKey, pluginThemeVars, projectAddMode, projectAddOverlay,
    selectedKanbanTask, setCreatingRootName, visibleMainEntries, worktreeCreateOverlay,
    worktreeSwitchOpen, worktreeSwitchOverlay,
  } = domain;
  // useAppViewComposition 返回值中本组件用到的部分
  const {
    activePendingPluginTrust, currentFileScrollKey, currentRootSlashCommandResult, drawerSessionSnapshot,
    handleAskUserAnswer, handleDrawerSessionFileClick, handleEditUserMessage, handleMainViewSwitcherChange,
    handleNodeManagerRefresh, handleProjectTreeRefresh, handleRemoveSessionRelatedFile, kanbanTaskPanel,
    onReloadFile, reloadingFile,
    renderRootGitContent, renderRootRelatedContent, renderRootWorktreeContent, rootSessionIndicators,
    sessionSidebar, sessionView, sessionViewerComposerOverlayInset, showUpdateButton,
    slashCommandResultForSession, switchToPluginView, switchToRawFileView, updateBusy,
    updateHelp, updateLabel, updateSummary, workspaceBoard,
  } = view;

  return (
    <ProjectNavigation.Provider value={navigation}>
    <PendingAsksProvider projectName={getRootDisplayName} openTask={async (ask) => {
      const { root_id: root, task_id: id, _nodeId: node, task_number: taskNumber } = ask;
      if (!root || !id || !node) return false;
      const details = await fetchTaskDetails(root, { taskNumber }, node);
      const detail = details.find(d => d.task?.id === id && d.task.root_id === root);
      if (!detail) return false;
      applyTaskDetails(root, [{ ...detail, task: { ...detail.task, _nodeId: node } }], false);
      recordTask(id, root, node);
      setSelectedKanbanTaskId(id);
      return true;
    }}>
    <ControlSyncProvider>
    <>
      <AppShell
        leftOpen={isLeftOpen}
        rightOpen={isRightOpen}
        sidebarsSwapped={sidebarsSwapped}
        fileSidebarFontScale={fontSizePreferences.fileSidebar}
        mainFontScale={fontSizePreferences.main}
        sessionSidebarFontScale={fontSizePreferences.sessionSidebar}
        onCloseLeft={() => setIsLeftOpen(false)}
        onCloseRight={() => setIsRightOpen(false)}
        onOpenLeft={() => setIsLeftOpen(true)}
        onOpenRight={() => setIsRightOpen(true)}
sidebar={<
        FileTreePanel
        actionHandlers={actionHandlers}
        agentConfigSwitchRequest={agentConfigSwitchRequest}
        creatingRootBusy={creatingRootBusy}
        creatingRootKind={creatingRootKind}
        creatingRootName={creatingRootName}
        currentRootId={currentRootId}
        currentRootIdRef={currentRootIdRef}
        currentRootNodeId={currentRootNodeId}
        entriesByPath={entriesByPath}
        expanded={expanded}
        file={file}
        fontSizePreferences={fontSizePreferences}
        getDisplayNodeColor={getDisplayNodeColor}
        gitDiffSideBySide={gitDiffSideBySide}
        handleCreateRootCancel={handleCreateRootCancel}
        handleCreateRootStart={handleCreateRootStart}
        handleCreateRootSubmit={handleCreateRootSubmit}
        handleMainViewSwitcherChange={handleMainViewSwitcherChange}
        handleNodeManagerRefresh={handleNodeManagerRefresh}
        handleOpenProjectAdd={handleOpenProjectAdd}
        handleProjectTreeRefresh={handleProjectTreeRefresh}
        handleRestartAgent={handleRestartAgent}
        handleRunAgentLifecycleCommand={handleRunAgentLifecycleCommand}
        handleStartUpdate={handleStartUpdate}
        isMobile={isMobile}
        mainView={mainView}
        mainViewRef={mainViewRef}
        mobileEnterKeySends={mobileEnterKeySends}
        onGoHome={onGoHome}
        projectAddMode={projectAddMode}
        projectAddOverlay={projectAddOverlay}
        projectTreeTab={projectTreeTab}
        renderRootGitContent={renderRootGitContent}
        renderRootRelatedContent={renderRootRelatedContent}
        renderRootWorktreeContent={renderRootWorktreeContent}
        rootEntries={rootEntries}
        rootSessionIndicators={rootSessionIndicators}
        selectedDirKey={selectedDirKey}
        sendShortcut={sendShortcut}
        setCodexRateLimitsRefreshToken={setCodexRateLimitsRefreshToken}
        setCreatingRootName={setCreatingRootName}
        setFontSizePreferences={setFontSizePreferences}
        setGitDiffSideBySide={setGitDiffSideBySide}
        setIsLeftOpen={setIsLeftOpen}
        setMobileEnterKeySends={setMobileEnterKeySends}
        setProjectTreeTab={setProjectTreeTab}
        setSendShortcut={setSendShortcut}
        setSidebarsSwapped={setSidebarsSwapped}
        setTreeSortMode={setTreeSortMode}
        showHiddenFiles={showHiddenFiles}
        showUpdateButton={showUpdateButton}
        sidebarsSwapped={sidebarsSwapped}
        switchMainView={switchMainView}
        treeSortMode={treeSortMode}
        updateBusy={updateBusy}
        updateHelp={updateHelp}
        updateLabel={updateLabel}
        updateSummary={updateSummary}
        />}
        rightSidebar={sessionSidebar}
main={<
        SessionPane
        sessionView={sessionView}
        showSessionPane={showSessionPane}
        actionHandlers={actionHandlers}
                activePendingPluginTrust={activePendingPluginTrust}
                clearFileCacheForRoot={clearFileCacheForRoot}
                currentDirectorySortMode={currentDirectorySortMode}
                currentDirectorySortOverride={currentDirectorySortOverride}
                currentFileEditing={currentFileEditing}
                currentFileScrollKey={currentFileScrollKey}
                currentMainContentView={currentMainContentView}
                currentRootDisplayName={currentRootDisplayName}
                currentRootId={currentRootId}
                currentRootIdRef={currentRootIdRef}
                directoryUploadAbortRef={directoryUploadAbortRef}
                directoryUploadProgress={directoryUploadProgress}
                file={file}
                fileEditStore={fileEditStore}
                fileRef={fileRef}
                fileScrollPositionsRef={fileScrollPositionsRef}
                getDirectorySortKey={getDirectorySortKey}
                getDisplayNodeColor={getDisplayNodeColor}
                getRootDisplayName={getRootDisplayName}
                gitDiff={gitDiff}
                gitDiffSideBySide={gitDiffSideBySide}
                handleCreateBlankFile={handleCreateBlankFile}
                handleCreateFolder={handleCreateFolder}
                handleDirectoryPathClick={handleDirectoryPathClick}
                handleDisablePendingPlugins={handleDisablePendingPlugins}
                handleFileViewerFileClick={handleFileViewerFileClick}
                handleFileViewerPathClick={handleFileViewerPathClick}
                handleGitDiffPathClick={handleGitDiffPathClick}
                handleOpenWorktreeLocation={handleOpenWorktreeLocation}
                handleRemoveCurrentRoot={handleRemoveCurrentRoot}
                handleRemoveCurrentWorktree={handleRemoveCurrentWorktree}
                handleRenameCurrentRoot={handleRenameCurrentRoot}
                handleSessionChipClick={handleSessionChipClick}
                handleSwitchWorktreeStart={handleSwitchWorktreeStart}
                handleTreeUpload={handleTreeUpload}
                handleTrustPendingPlugins={handleTrustPendingPlugins}
                handleViewerSelectionChange={handleViewerSelectionChange}
                kanbanTaskPanel={kanbanTaskPanel}
                mainDirectoryError={mainDirectoryError}
                mainView={mainView}
                managedRootByIdRef={managedRootByIdRef}
                matchedPlugin={matchedPlugin}
                onReloadFile={onReloadFile}
                reloadingFile={reloadingFile}
                persistFileScrollPositions={persistFileScrollPositions}
                pluginBypass={pluginBypass}
                pluginContentRef={pluginContentRef}
                pluginHandlers={pluginHandlers}
                pluginLoading={pluginLoading}
                pluginRender={pluginRender}
                pluginRendererKey={pluginRendererKey}
                pluginThemeVars={pluginThemeVars}
                projectAddMode={projectAddMode}
                projectAddOverlay={projectAddOverlay}
                refreshGitStatus={refreshGitStatus}
                refreshTreeDir={refreshTreeDir}
                selectedDir={selectedDir}
                selectedDirRef={selectedDirRef}
                selectedSession={selectedSession}
                setDirectorySortOverrides={setDirectorySortOverrides}
                setEntriesByPath={setEntriesByPath}
                setFile={setFile}
                setPluginBypass={setPluginBypass}
                setScheduledAgentDialogOpen={setScheduledAgentDialogOpen}
                showHiddenFiles={showHiddenFiles}
                switchToPluginView={switchToPluginView}
                switchToRawFileView={switchToRawFileView}
                t={t}
                visibleMainEntries={visibleMainEntries}
                workspaceBoard={workspaceBoard}
                workspaceOpen={workspaceOpen}
                worktreeCreateOverlay={worktreeCreateOverlay}
                worktreeSwitchOpen={worktreeSwitchOpen}
                worktreeSwitchOverlay={worktreeSwitchOverlay}
        />}
footer={<>
        <AppActionBar
        actionBarInputHistory={actionBarInputHistory}
        actionBarQueuedMessages={actionBarQueuedMessages}
        actionBarSession={actionBarSession}
        actionHandlers={actionHandlers}
        agentsVersion={agentsVersion}
        attachedFileContext={attachedFileContext}
        canOpenSessionDrawer={canOpenSessionDrawer}
        codexRateLimitsRefreshToken={codexRateLimitsRefreshToken}
        currentRootId={currentRootId}
        currentRootNodeId={currentRootNodeId}
        currentRootIdRef={currentRootIdRef}
        currentRootSlashCommandResult={currentRootSlashCommandResult}
        detachedBoundSession={detachedBoundSession}
        drawerOpenByRootRef={drawerOpenByRootRef}
        editDraftRequest={editDraftRequest}
        getDisplayNodeColor={getDisplayNodeColor}
        handleCancelCurrentTurn={handleCancelCurrentTurn}
        handleClearFileContext={handleClearFileContext}
        handleNewSession={handleNewSession}
        handleRemoveQueuedMessage={handleRemoveQueuedMessage}
        handleRequestFileContext={handleRequestFileContext}
        handleSelectSession={handleSelectSession}
        handleSendMessage={handleSendMessage}
        handleSendQueuedMessageNow={handleSendQueuedMessageNow}
        handleSteerQueuedMessage={handleSteerQueuedMessage}
        handleSetPlanMode={handleSetPlanMode}
        handleUpdateQueuedMessage={handleUpdateQueuedMessage}
        interactionModeRef={interactionModeRef}
        isDrawerOpen={isDrawerOpen}
        isMobile={isMobile}
        mainView={mainView}
        managedRootByIdRef={managedRootByIdRef}
        mobileEnterKeySends={mobileEnterKeySends}
        normalizeMode={normalizeMode}
        pendingPlanMode={pendingPlanMode}
        renderRootSlashCommandResult={renderRootSlashCommandResult({copiedSlashCommandKeys, copyText, reportError, setCopiedSlashCommandKeys, slashCopyResetTimersRef, t})}
        scopedRootKey={scopedRootKey}
        sendShortcut={sendShortcut}
        setDrawerOpenForRoot={setDrawerOpenForRoot}
        setInteractionMode={setInteractionMode}
        status={status}
        />
        {isMobile && <MobileNavigation root={currentRootId} value={mainView} onChange={handleMainViewSwitcherChange} />}
        </>}
drawer={isDrawerOpen && mainView === "files" ? <
        SessionSheet
        BottomSheet={BottomSheet}
        actionHandlers={actionHandlers}
        availableAgents={availableAgents}
        currentRootId={currentRootId}
        currentRootIdRef={currentRootIdRef}
        currentSession={currentSession}
        drawerLoadingSessionByRoot={drawerLoadingSessionByRoot}
        drawerScrollRef={drawerScrollRef}
        drawerSessionSnapshot={drawerSessionSnapshot}
        getDisplayNodeColor={getDisplayNodeColor}
        gitFileStatsByPath={gitFileStatsByPath}
        handleAskUserAnswer={handleAskUserAnswer}
        handleDrawerSessionFileClick={handleDrawerSessionFileClick}
        handleEditUserMessage={handleEditUserMessage}
        handleForkAgentMessage={handleForkAgentMessage}
        handleRemoveSessionRelatedFile={handleRemoveSessionRelatedFile}
        handleSelectSession={handleSelectSession}
        interactionModeRef={interactionModeRef}
        isDrawerOpen={isDrawerOpen}
        mainView={mainView}
        managedRootByIdRef={managedRootByIdRef}
        selectedKanbanTaskId={selectedKanbanTaskId}
        sessionViewerComposerOverlayInset={sessionViewerComposerOverlayInset}
        setDrawerOpenForRoot={setDrawerOpenForRoot}
        setInteractionMode={setInteractionMode}
        slashCommandResultForSession={slashCommandResultForSession}
        t={t}
        /> : null}
      />
<TaskInlineEditPanel
      PanelShell={PanelShell}
      applyTaskInlineCandidate={applyTaskInlineCandidate}
      appendTaskInlineAttachments={appendTaskInlineAttachments}
      closeTaskEditDialog={closeTaskEditDialog}
      composerInputStyle={composerInputStyle}
      currentRootId={currentRootId}
      getNodeIdForRoot={getNodeIdForRoot}
      handleTaskInlineAttachmentChange={handleTaskInlineAttachmentChange}
      isMobile={isMobile}
      managedRootByKeyRef={managedRootByKeyRef}
      managedRootByIdRef={managedRootByIdRef}
      removeTaskInlineAttachment={removeTaskInlineAttachment}
      saveTaskInlineEdit={saveTaskInlineEdit}
      setTaskInlineActiveToken={setTaskInlineActiveToken}
      setTaskInlineCandidateIndex={setTaskInlineCandidateIndex}
      setTaskInlineCandidates={setTaskInlineCandidates}
      setTaskInlineEdit={setTaskInlineEdit}
      switchTaskInlineEditProject={switchTaskInlineEditProject}
      t={t}
      taskCreateProjectOptions={taskCreateProjectOptions}
      taskInlineActiveToken={taskInlineActiveToken}
      taskInlineAttachmentInputRef={taskInlineAttachmentInputRef}
      taskInlineCandidateIndex={taskInlineCandidateIndex}
      taskInlineCandidateItemRefs={taskInlineCandidateItemRefs}
      taskInlineCandidates={taskInlineCandidates}
      taskInlineEdit={taskInlineEdit}
      taskInlineEditorRef={taskInlineEditorRef}
      taskInlineSaving={taskInlineSaving}
      taskInlineUploadAbortRef={taskInlineUploadAbortRef}
      taskInlineUploadProgress={taskInlineUploadProgress}
      taskWorktreeBranches={taskWorktreeBranches}
      taskWorktreeBranchesLoading={taskWorktreeBranchesLoading}
      taskWorktreeBranchError={taskWorktreeBranchError}
      agents={availableAgents}
      />
      <ScheduledAgentTaskDialog
        open={scheduledAgentDialogOpen}
        rootId={currentRootId}
        agents={availableAgents}
        onClose={() => setScheduledAgentDialogOpen(false)}
      />
<RunSessionsContext.Provider value={view.boardSessionByKey}>
      <TaskDetailPanelGate
      getDisplayNodeColor={getDisplayNodeColor}
      applyTaskDetails={applyTaskDetails}
      currentRootId={currentRootId}
      currentRootIdRef={currentRootIdRef}
      dropKanbanTask={dropKanbanTask}
      getNodeIdForRoot={getNodeIdForRoot}
      handleTaskSessionDrawerOpen={handleTaskSessionDrawerOpen}
      selectedKanbanTask={selectedKanbanTask}
      setSelectedKanbanTaskId={setSelectedKanbanTaskId}
      taskDetailsById={taskDetailsById}
      agents={availableAgents}
      />
      </RunSessionsContext.Provider>
      <ApkUpdatePrompt />
      <SyncConflictPanel />
      <SessionMaintenancePanel />
      <ToastContainer />
      <DialogHost />
    </>
    </ControlSyncProvider>
    </PendingAsksProvider>
    </ProjectNavigation.Provider>
  );
}
