import { readFileSync } from 'node:fs';
import { test, expect } from 'vitest';

const read = (path) => readFileSync(new URL(path, import.meta.url), 'utf8');

test('project workspace controls live in the header and board columns follow the panel width', () => {
  const header = read('../src/components/file/DefaultListView.tsx');
  const workspace = read('../src/components/task/ProjectWorkspace.tsx');
  const board = read('../src/components/task/TaskBoardView.tsx');
  const css = read('../src/components/task/projectWorkspace.css');
  expect(header.indexOf('data-project-workspace-controls')).toBeGreaterThan(-1);
  expect(header.indexOf('data-project-workspace-controls')).toBeLessThan(header.indexOf('<MoreMenuButton'));
  expect(workspace).toContain('createPortal');
  expect(workspace).not.toContain('<strong title={name}>{name}</strong>');
  expect(board).toContain('pr-board-grid');
  expect(css).toMatch(/container-type:\s*inline-size/);
  expect(css).toMatch(/@container\s*\(max-width:\s*899px\)/);
  expect(css).toMatch(/@container\s*\(max-width:\s*449px\)/);
});

test('project conversation is directly writable and renders replies as Markdown', () => {
  const workspace = read('../src/components/task/ProjectWorkspace.tsx');
  const hook = read('../src/components/task/useProjectWorkspace.ts');
  expect(read('../src/components/task/ProjectPlanRow.tsx')).toContain('MarkdownViewer');
  expect(workspace).not.toContain('link_conflict');
  expect(workspace).not.toMatch(/revoked|revocable/);
  expect(workspace).not.toMatch(/view\?\.enabled\s*&&/);
  expect(workspace).not.toContain('view?.ready && view.active');
  expect(workspace).not.toContain('action: "initialize"');
  expect(workspace).not.toContain('action: "default"');
  expect(hook).toContain('action: "message", body: text, request_id: attempt.current.id');
});

test('project chat mounts the normal viewer and composer with its own transport', () => {
  const workspace = read('../src/components/task/ProjectWorkspace.tsx');
  const viewer = read('../src/components/session/SessionViewer.tsx');
  expect(workspace).toContain('<SessionViewer');
  expect(workspace).toContain('<ActionBar');
  expect(workspace).not.toMatch(/<textarea|pr-bubble|pr-compose/);
  expect(viewer).toContain('const sessionKey = externalHistory ? null :');
  expect(workspace).toContain('onSendMessage={w.send}');
  expect(workspace).toContain('onCancelCurrentTurn={w.stop}');
});

test('project Agent uses the composer next to attachments, without a panel border or duplicate status', () => {
  const css = read('../src/components/task/projectWorkspace.css');
  const controls = read('../src/components/action/ActionBarControls.tsx');
  const viewer = read('../src/components/session/SessionViewer.tsx');
  expect(css.match(/\.pr-panel:not\(\[hidden\]\) \{[^}]*\}/)?.[0]).not.toMatch(/border|radius/);
  expect(controls).toMatch(/<AgentSelector[\s\S]*?projectAgent\.select[\s\S]*?attachmentInputRef\.current\?\.click/);
  expect(viewer).toContain('(!externalHistory || externalHistory.status || externalHistory.statusNotice) && <SessionViewerStatusBar');
  expect(viewer).toContain('statusNotice={externalHistory?.statusNotice}');
});

test('project composer shares global Ask and scopes usage to the project session', () => {
  const bar = read('../src/components/action/ActionBar.tsx');
  const workspace = read('../src/components/task/ProjectWorkspace.tsx');
  const chips = read('../src/components/action/ComposerTopChips.tsx');
  expect(bar).not.toContain('!currentSession?.projectNodeId && <ComposerTopChips');
  expect(workspace).toContain('session_key: view?.session_key');
  expect(workspace).not.toMatch(/AskCard|SessionPendingApprovals/);
  expect(chips).toContain('<GlobalPendingAskCenter');
  expect(chips).toContain('boundSession?.projectNodeId || mappedNodeId');
  expect(chips).not.toContain('showContext=');
  expect(workspace).toContain('status: view?.session_status');
  expect(read('../src/components/task/projectChatRows.ts')).toContain('timestamp: msg.answered_at');
});

test('project chat uses the full ordinary chat width only while visible', () => {
  const list = read('../src/components/file/DefaultListView.tsx');
  const css = read('../src/components/task/projectWorkspace.css');
  expect(list).toContain('className="task-view-content"');
  expect(list).toContain('paddingInline: "var(--task-view-inset, 8px)"');
  expect(css).toMatch(/\.task-view-content:has\(> \.pr-board-container \.pr-panel:not\(\[hidden\]\)\)\s*\{\s*--task-view-inset: 0;/);
  expect(css).toMatch(/\.pr-divider \+ \.pr-board\s*\{\s*padding-inline-end: 8px;/);
});

test('project view switch fits the header and follows the breadcrumb node color', () => {
  const header = read('../src/components/file/DefaultListView.tsx');
  const css = read('../src/components/task/projectWorkspace.css');
  expect(header).toContain('...projectAccentStyle(rootColor)');
  expect(read('../src/components/task/ProjectWorkspace.tsx')).toContain('className="pr-tabs" style={projectAccentStyle(rootColor)}');
  expect(css).toMatch(/\.pr-tabs \[role="group"\]\s*\{[^}]*min-height: var\(--project-control-height\);[^}]*padding: 1px;/);
  expect(read('../src/shared/rootBadgeStyle.ts')).toContain('minHeight: "var(--project-control-height)"');
  expect(css).toMatch(/\.pr-tabs button\[aria-pressed="true"\]\s*\{[^}]*color: var\(--accent-color\);/);
  expect(read('../src/styles/buttons.css')).toMatch(/header \.project-header-action::after\s*\{[^}]*height: var\(--control-height-md\);/);
});

test('inactive view labels use muted blue-grey while the selected label carries the emphasis', () => {
  const css = read('../src/components/task/projectWorkspace.css');
  expect(css).toMatch(/\.pr-tabs button\s*\{[^}]*font-weight: 500;[^}]*color: light-dark\(#5e6b80, var\(--text-secondary\)\);/);
  expect(css).toMatch(/\.pr-tabs button\[aria-pressed="true"\]\s*\{[^}]*font-weight: 600;[^}]*box-shadow: 0 1px 3px rgb\(15 23 42 \/ 8%\);/);
});

test('project chat has no persistent pause control or authorization toolbar', () => {
  const panel = read('../src/components/task/ProjectWorkspace.tsx');
  const menu = read('../src/components/file/DefaultListViewMenu.tsx');
  const service = read('../src/services/task/projectWorkspace.ts');
  expect(menu).not.toContain('data-project-workspace-menu');
  expect(panel + service).not.toMatch(/pr-menu|pr-top|pr-state|revoke_read|issue_read|pr\.(pause|resume)/);
  expect(panel).toContain('<ProjectPlanRow');
});

test('board lanes extend behind the cards and the switch track matches the project badge', () => {
  const board = read('../src/components/task/TaskBoardView.tsx');
  const css = read('../src/components/task/projectWorkspace.css');
  expect(board).toContain('className="pr-lane"');
  expect(css).toMatch(/\.pr-lane\s*\{[^}]*background:/);
  expect(css).toMatch(/\.pr-lane\s*\{[^}]*box-sizing: border-box/);
  expect(css).toMatch(/\.pr-tabs \[role="group"\]\s*\{[^}]*background: var\(--node-badge-bg\);/);
  expect(css).toMatch(/\.pr-tabs button\[aria-pressed="true"\]\s*\{[^}]*box-shadow: 0 1px/);
});

test('project selector forwards model capability, effective effort and project-only save', () => {
  const workspace = read('../src/components/task/ProjectWorkspace.tsx');
  const controls = read('../src/components/action/ActionBarControls.tsx');
  expect(workspace).toContain('default_model_id: a.default_model_id');
  expect(workspace).toContain('effort: w.queued ? w.queued.effort : view?.effort');
  expect(controls).toContain('onEffortChange={currentSession.projectAgent.selectEffort}');
  expect(controls).toContain('effort={currentSession.effort}');
});

test("project users can preselect the next model while the current answer streams", () => {
  const controls = read('../src/components/action/ActionBarControls.tsx');
  const panel = read('../src/components/task/ProjectWorkspace.tsx');
  expect(controls).not.toContain("lockModel={currentSession.pending}");
  expect(panel).toContain("w.selectNext");
  expect(panel).toContain("pr.nextModel");
  expect(controls).toContain("queuedSelection={currentSession.projectAgent.queued}");
  expect(read('../src/components/agent/AgentSelectorMenuHeader.tsx')).toContain('onClick={queuedSelection.cancel}');
  const head = panel.slice(panel.indexOf('<div className="pr-head">'), panel.indexOf('<SessionViewer'));
  expect(head).not.toMatch(/role="(status|alert)"|<button/);
  expect(panel).not.toContain("pr.stopUnknown");
  expect(panel).not.toContain("!w.pending && !w.busy");
});

test('managed task rows have one accessible detail entry and no recovery surface', () => {
  const list = read('../src/components/task/ManagedTaskList.tsx');
  const workspace = read('../src/components/task/ProjectWorkspace.tsx');
  expect(list).toContain('className="pr-managed-row"');
  expect(list).not.toContain('onRecovery');
  expect(workspace).not.toContain('ProjectTaskRecovery');
  expect(workspace).not.toContain('onRecovery=');
  expect(workspace).toContain('managedTasks={view.managed_tasks}');
});

test('same-board refresh keeps the open task list and avoids replaying the cache', () => {
  const board = read('../src/app/useTaskBoard.ts');
  expect(board).toContain('const keepVisible = displayedScope.current === scopeKey;');
  expect(board).toContain('if (!keepVisible) setKanbanTasksLoading(true)');
  expect(board).toMatch(/keepVisible \? \[\] : await getCachedTaskDetails/);
  expect(board).toMatch(/if \(\(resolveNodeId\(targetRoot\).*?!== snapNode\).*?[\s\S]*?displayedScope.current = scopeKey/);
});

test('managed tasks and the plan share disclosure behavior and the task detail entry', () => {
  const list = read('../src/components/task/ManagedTaskList.tsx');
  const plan = read('../src/components/task/ProjectPlanRow.tsx');
  const board = read('../src/components/task/TaskBoardView.tsx');
  for (const view of [list, plan]) {
    expect(view).toContain('name="project-overview"');
    expect(view).toContain('<DisclosureSummary');
  }
  expect(board).toMatch(/onOpenTask=\{\(task\).*?openWorkspaceTaskDetail\(\{ root_id: currentRootId, nodeId: projectNodeId/);
});

test("项目概览与会话正文对齐，等待提示复用普通尾行", () => {
  const css = read("../src/components/task/projectWorkspace.css");
  const viewer = read("../src/components/session/SessionViewer.tsx");
  expect(css).toMatch(/\.pr-head\s*\{[^}]*margin: 2px 16px/);
  expect(viewer).toMatch(/externalHistory \? \{ paddingTop: "4px" \}/);
  expect(css).not.toContain(".pr-feedback");
});

test("项目计划与在管任务共用紧凑行高，路线图吸顶和滚动避让跟随标题", () => {
  const css = read("../src/components/task/projectWorkspace.css");
  const tasks = read("../src/components/task/managedTaskList.css");
  expect(css).toContain("--plan-row-height: 28px");
  expect(css).toMatch(/@media \(pointer: coarse\)[^{]*\{\s*\.pr-plan\s*\{[^}]*--plan-row-height: 32px/);
  expect(css).toMatch(/\.pr-plan summary\s*\{[^}]*min-height: var\(--plan-row-height\)/);
  expect(css).toContain("scroll-padding-block-start: var(--plan-row-height)");
  expect(css).toMatch(/\.pr-plan-roadmap > summary\s*\{\s*position: sticky;\s*top: var\(--plan-row-height\)/);
  expect(tasks).toMatch(/\.pr-managed-row\s*\{[^}]*min-height: var\(--plan-row-height\)/);
});

test('mobile board leaves room for the project and delegates back to the system', () => {
  const header = read('../src/components/file/DefaultListView.tsx');
  const picker = read('../src/layout/ProjectNavigation.tsx');
  expect(read('../src/layout/ViewHeader.tsx')).toContain('!isMobile && showToggles && canReturn');
  expect(header).toContain('isMobile && showTaskKanban && !workspaceMode');
  expect(header).toContain('mobileBoard && { marginRight: 8 }');
  expect(header + picker).not.toContain('--board-control-height');
  expect(picker).toContain('...projectNameStyle');
  expect(read('../src/components/task/projectWorkspace.css')).toContain('.pr-tabs[data-mobile] button { padding-inline: 5px; }');
});
