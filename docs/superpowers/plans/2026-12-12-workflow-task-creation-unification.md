# Workflow Task Creation Unification Implementation Plan

> Scope IDs: G-YP（claimed 2026-12-12T02:59Z）

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make task creation from the web panel and CLI use one workflow catalog and one execution-reference contract, so temporary workflows are visible and runnable from both surfaces.

**Architecture:** Extend the existing workflow availability response with a resolved execution reference instead of creating another API or task backend. Preserve workflow ID identity for UI selection, send an immutable draft/version reference at task creation, and let the CLI accept a bare workflow ID by resolving it server-side. Auto-selection remains limited to published versions because it cannot safely bind to an editable draft.

**Tech Stack:** Go 1.26, React/TypeScript, existing MindFS agent gateway, SQLite kanban tasks, file-backed workflow stores.

**Spec:** No separate design document. This plan records the approved direction from the 2026-12-12 investigation: task creation is already unified at `POST /api/tasks`; the split is workflow visibility and execution-reference resolution.

## Global Constraints

- Keep the task backend unified at `/api/tasks`; do not add a second task API.
- Use workflow ID for identity and display; use `latest_ref` for execution.
- A selected temporary/draft workflow must create a task and resolve to that draft revision.
- Explicit published-version references remain supported.
- Automatic workflow selection may continue to choose only published versions; it must not silently execute an editable draft.
- Worker-local workflows remain node-scoped; no worker source repository or worker build is required.
- Follow Conventional Commits in Chinese and register affected fork customizations with the claimed `Scope: G-XX`.
- Run focused tests first, then relevant full packages and `make check-upstream`.

## Review Focus

- A selected draft disappears or changes before task dispatch: the response must carry the selected draft revision, and dispatch must fail visibly if that revision is gone.
- A workflow has both a draft and published versions: UI identity remains the workflow ID, while the selected execution reference identifies the draft revision.
- CLI passes a bare workflow ID: it resolves through the same server contract instead of rejecting the input solely for lacking `:vN` or `:draft-rN`.
- Existing scheduled workflows keep requiring an explicit published version; the new reference is not retrofitted into that separate creation path.
- Worker and controller catalogs may differ: each request resolves against its own available catalog without copying control-plane authority to workers.

---

### Task 1: Resolve bare workflow IDs server-side

**Files:**
- Modify: `server/internal/kanban/activity_service_workflow.go:40-100`
- Test: `server/internal/kanban/workflow_selection_ref_test.go` (create; keep below the 500-line Go file limit)

**Interfaces:**
- Consumes: `ActivityService.resolveWorkflowVersion`, `WorkflowStore.GetDraft`, `publishedStores`.
- Produces: unchanged `resolveWorkflowVersion(ctx, userInput, choice, versionID)` semantics; a bare workflow ID resolves to its latest local draft when no published version exists.

- [ ] **Step 1: Write failing draft-resolution tests**

Add `TestResolveWorkflowVersionBareIDUsesLatestDraft`, `TestResolveWorkflowVersionPrefersPublishedVersionForBareID`, and `TestResolveWorkflowVersionExplicitDraftReferenceStaysPinned`. Create one draft-only workflow and one workflow with both draft and published versions in separate stores, then assert that the draft-only bare ID resolves to `<id>:draft-rN`, the mixed workflow resolves to its latest published version, and an explicit draft reference remains unchanged.

- [ ] **Step 2: Run the focused tests and confirm RED**

Run: `go test ./server/internal/kanban -run 'TestResolveWorkflowVersion' -count=1`

Expected: the draft-only bare-ID case fails with `ErrVersionNotFound`.

- [ ] **Step 3: Implement the smallest resolution change**

In `resolveWorkflowVersion`, after explicit draft-reference handling and before the first `getVersionInOrder`, attempt a bare-ID draft resolution from the local workflow store. Prefer an existing published version when one exists so current task behavior does not silently change; use the local draft only when no published version is available. Preserve the existing pull-and-retry behavior and do not alter the `choice=empty` recommender path.

- [ ] **Step 4: Run focused tests and confirm GREEN**

Run: `go test ./server/internal/kanban -run 'TestResolveWorkflowVersion' -count=1`

Expected: all three tests pass.

- [ ] **Step 5: Commit the logical unit**

Commit only the resolver and its focused test with:

`fix(kanban): 统一临时工作流的裸 ID 解析`

---

### Task 2: Expose one execution reference from the available catalog

**Files:**
- Modify: `server/internal/api/http_workflows.go:213-270`
- Test: `server/internal/api/http_workflow_available_ref_test.go` (create)

**Interfaces:**
- Consumes: `GET /api/workflows/available`, `WorkflowMeta`, `WorkflowStore.GetDraft`, `WorkflowStore.ListVersions`.
- Produces: `workflowAvailableItem.latest_ref` as `string`, plus `latest_ref_kind` as `draft|published|""`; the existing workflow ID fields remain unchanged.

- [ ] **Step 1: Write failing API tests**

Add `TestWorkflowsAvailableReturnsLatestRunnableReference` covering three workflows: draft-only, published-only, and both draft and published. Assert the ID remains stable, draft-only returns `<id>:draft-rN` with kind `draft`, published-only returns the latest `<id>:vN` with kind `published`, and a mixed workflow returns the published version so existing automatic behavior is preserved.

- [ ] **Step 2: Run the focused API test and confirm RED**

Run: `go test ./server/internal/api -run 'TestWorkflowsAvailableReturnsLatestRunnableReference' -count=1`

Expected: response JSON does not contain `latest_ref` / `latest_ref_kind`.

- [ ] **Step 3: Implement response enrichment**

Add `LatestRef string` and `LatestRefKind string` to `workflowAvailableItem`. Compute each available workflow’s execution reference from the same store used by the request: local draft first only when there is no published version, otherwise latest published version. Do not change `ListAvailable` filtering; this task only reports how the already-visible workflow should be executed.

- [ ] **Step 4: Run focused API test and confirm GREEN**

Run: `go test ./server/internal/api -run 'TestWorkflowsAvailableReturnsLatestRunnableReference' -count=1`

Expected: the endpoint returns stable IDs and resolvable references for both temporary and published workflows.

- [ ] **Step 5: Commit the logical unit**

Commit only the API response and its focused test with:

`feat(api): 工作流目录返回统一可执行引用`

---

### Task 3: Make the web panel submit the selected workflow reference

**Files:**
- Modify: `web/src/shared/workflowModel.ts:160-175`
- Modify: `web/src/services/workflows.ts`
- Modify: `web/src/components/task/WorkflowOptionList.tsx`
- Modify: `web/src/components/task/WorkflowSelector.tsx`
- Test: `web/tests/workflow-selector.test.mjs`
- Test: `web/tests/task-create-panel.test.mjs`

**Interfaces:**
- Consumes: `latest_ref`, `latest_ref_kind` from Task 2.
- Produces: `WorkflowMeta.latest_ref?: string`, `WorkflowMeta.latest_ref_kind?: "draft" | "published"`; `WorkflowOptionListProps.onSelect(id, name, executionRef)`; task creation sends `workflow_version_id=executionRef`.

- [ ] **Step 1: Write failing frontend contract tests**

Extend the workflow-selector test so normalized available items retain `latest_ref` and `latest_ref_kind`. Extend the task-panel test so selecting a draft workflow calls `createTask` with `workflow_choice="specified"` and the returned `latest_ref`, not the bare workflow ID. Assert the UI still displays the workflow name and does not expose the reference as editable user text.

- [ ] **Step 2: Run focused frontend tests and confirm RED**

Run: `node --test web/tests/workflow-selector.test.mjs web/tests/task-create-panel.test.mjs`

Expected: assertions fail because the model does not retain the reference and the selector submits only the ID.

- [ ] **Step 3: Implement the minimal UI wiring**

Add optional fields to `WorkflowMeta`; preserve them in `normalizeWorkflowMeta`; pass the selected execution reference through `WorkflowOptionList` and `WorkflowSelector`; use it as `workflow_version_id` while retaining workflow ID as the selected identity. Render a compact `临时` badge only when `latest_ref_kind="draft"`; do not create a new picker component or change the control-plane request path.

- [ ] **Step 4: Run focused frontend tests and confirm GREEN**

Run: `node --test web/tests/workflow-selector.test.mjs web/tests/task-create-panel.test.mjs`

Expected: both tests pass and task creation carries the selected draft reference.

- [ ] **Step 5: Commit the logical unit**

Commit only the frontend model, selector wiring, and tests with:

`feat(web): 任务面板创建任务时使用临时工作流引用`

---

### Task 4: Accept bare workflow IDs in the CLI

**Files:**
- Modify: `cli/cmd/agent_cli_task.go:322-343`
- Modify: `internal/agentskills/skills/mindfs-tasks.md`
- Test: `cli/cmd/agent_cli_task_workflow_ref_test.go` (create)

**Interfaces:**
- Consumes: Task 1 server-side resolution and Task 2 reference semantics.
- Produces: `normalizeWorkflowSelection(workflow, versionID string) (choice, versionID string, err error)` accepts a bare workflow ID as `specified` + bare ID, while preserving explicit `:vN` and `:draft-rN` references.

- [ ] **Step 1: Write failing CLI normalization tests**

Add `TestNormalizeWorkflowSelectionAcceptsBareWorkflowID`, `TestNormalizeWorkflowSelectionKeepsExplicitReferences`, and a gateway request test showing `mindfs task create ... --workflow temp-workflow` posts `workflow_choice="specified"` and `workflow_version_id="temp-workflow"`.

- [ ] **Step 2: Run focused CLI tests and confirm RED**

Run: `go test ./cli/cmd -run 'TestNormalizeWorkflowSelection|TestCLITaskCreateWorkflow' -count=1`

Expected: bare workflow ID still returns the “a bare workflow id has no version” usage error.

- [ ] **Step 3: Implement CLI acceptance and documentation**

Return `("specified", workflow, nil)` for a non-empty bare ID when it does not conflict with `--workflow-version-id`. Update the usage and `mindfs-tasks` skill to show both `--workflow <id>` and `--workflow <id>:draft-rN` / `<id>:vN`; state that a bare ID resolves server-side and temporary workflows are visible when the catalog returns them.

- [ ] **Step 4: Run focused CLI tests and confirm GREEN**

Run: `go test ./cli/cmd -run 'TestNormalizeWorkflowSelection|TestCLITaskCreateWorkflow' -count=1`

Expected: bare IDs and explicit references both pass.

- [ ] **Step 5: Commit the logical unit**

Commit only CLI normalization, skill documentation, and its focused test with:

`feat(cli): 创建任务接受裸工作流 ID`

---

### Task 5: Register the customization and verify the unified contract

**Files:**
- Modify: `docs/upstream-customizations.yaml`
- Test: focused tests from Tasks 1–4
- Verify: full relevant Go packages, frontend tests, and `make check-upstream`

**Interfaces:**
- Consumes: all changed files from Tasks 1–4.
- Produces: one registered fork-customization group linking implementation files to targeted tests and stable anchors.

- [ ] **Step 1: Register affected fork customizations**

Use the claimed Scope ID. Register the resolver, available-catalog response, web selector wiring, and CLI normalization with concise why/symptom text and exact anchors for `resolveWorkflowVersion`, `workflowAvailableItem`, `WorkflowOptionList`, and `normalizeWorkflowSelection`. List the corresponding focused tests.

- [ ] **Step 2: Run focused contract tests together**

Run:

```bash
go test ./server/internal/kanban ./server/internal/api ./cli/cmd -run 'TestResolveWorkflowVersion|TestWorkflowsAvailableReturnsLatestRunnableReference|TestNormalizeWorkflowSelection|TestCLITaskCreateWorkflow' -count=1
node --test web/tests/workflow-selector.test.mjs web/tests/task-create-panel.test.mjs
```

Expected: all focused tests pass.

- [ ] **Step 3: Run the relevant full packages**

Run:

```bash
go test ./server/internal/kanban ./server/internal/api ./cli/cmd -count=1
node --test web/tests/workflow-selector.test.mjs web/tests/task-create-panel.test.mjs
```

Expected: no failures; no new Go file exceeds the 500-line hard limit.

- [ ] **Step 4: Run fork-customization gate**

Run: `make check-upstream`

Expected: all committed changed files are covered and every anchor resolves.

- [ ] **Step 5: Commit registration and final documentation**

Commit only the customization registration and any final skill text with:

`chore(upstream): 登记工作流创建统一定制`

Do not push, deploy, restart a service, or alter worker-local workflow authority.