// run 模式编辑器的入口与装配契约（source contract，仓库惯例）：
//   看板 → RunViewEntry 按钮 → context launcher → 面板状态 → WorkflowDraftEditor
//   分发到 WorkflowRunEditorView（run 作用域 AI 作者 + CAS 保存）。
// 组件渲染需要 DOM；这里钉的是「谁接谁、带什么参数」的装配事实。
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "vitest";

const root = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

test("WorkflowRunEditorContext：provider + launcher hook，看板外取到 null", () => {
  const src = read("src/components/task/WorkflowRunEditorContext.tsx");
  assert.match(src, /createContext/);
  assert.match(src, /export function WorkflowRunEditorProvider/);
  assert.match(src, /export function useWorkflowRunEditorLauncher/);
  // 看板之外（无 provider）launcher 为 null，调用方按「不渲染按钮」处理。
  assert.match(src, /useContext\(/);
  assert.match(src, /createContext<[^>]*\| null>\(null\)/, "context 默认 null");
});

test("看板面板拥有 run 编辑状态：provider 包住看板，runContext 传给编辑器，关闭即清", () => {
  const src = read("src/app/useAppKanbanTaskPanel.tsx");
  assert.match(src, /workflowEditorRun/, "面板持有 run 坐标状态");
  assert.match(src, /WorkflowRunEditorProvider/, "provider 包住看板，RunViewEntry 才能拿到 launcher");
  assert.match(src, /onLaunch=/);
  assert.match(src, /runContext=\{workflowEditorRun \?\? undefined\}/, "run 坐标进编辑器槽位");
  assert.match(src, /setWorkflowEditorRun\(null\)/, "关闭/离开看板清掉 run 坐标");
});

test("RunViewEntry：有 WorkflowRun 时显示「编辑未执行节点」按钮并经 launcher 打开 run 编辑器", () => {
  const src = read("src/components/task/RunViewEntry.tsx");
  assert.match(src, /useWorkflowRunEditorLauncher/);
  assert.match(src, /data-testid="run-view-edit-untriggered"/);
  assert.match(src, /launchRunEditor\(\{ rootId, taskId, nodeId \}\)/, "坐标三件套原样上抛");
  assert.match(src, /task\.runView\.editUntriggered/);
  // 按钮只在 launcher 存在（看板内）时渲染。
  assert.match(src, /launchRunEditor \? \(/);
});

test("WorkflowDraftEditor：runContext 存在时分发到 run 编辑器，草稿/新建路径不动", () => {
  const src = read("src/components/task/WorkflowDraftEditor.tsx");
  assert.match(src, /runContext\?: WorkflowRunEditorTarget/);
  assert.match(src, /if \(props\.runContext\)/, "分发早于草稿 hook，避免条件 hook");
  assert.match(src, /<WorkflowRunEditorView/);
  // 草稿模式的既有事实原样保留。
  assert.match(src, /data-testid="workflow-draft-save"/);
  assert.match(src, /useBackLayer\(true, close\)/);
});

test("WorkflowRunEditorView：run 作用域作者 + 冻结画布 + CAS 保存 + 冲突横幅", () => {
  const src = read("src/components/task/WorkflowRunEditorView.tsx");
  assert.match(src, /useWorkflowRunEditor\(/, "状态来自 run 编辑器 hook，不是草稿 hook");
  assert.doesNotMatch(src, /useWorkflowDraftEditor/, "run 模式不碰草稿生命周期");
  assert.match(src, /data-testid="workflow-run-editor"/);
  assert.match(src, /lockedNodeIDs=\{editor\.frozenNodeIDs\}/, "冻结集合进画布");
  assert.match(src, /data-testid="workflow-run-save"/);
  assert.match(src, /editor\.save\(\)/, "保存走 hook 的 CAS");
  assert.match(src, /data-testid="workflow-run-revert"/);
  assert.match(src, /editor\.reload\(\)/, "还原 = 重拉服务端图");
  assert.match(src, /data-testid="workflow-run-editor-conflict"/);
  assert.match(src, /task\.workflowRunEditor\.conflict/, "冲突横幅有文案");
  // AI 作者：scope "run" + 真实坐标；应用后重拉。
  assert.match(src, /scope: "run"/);
  assert.match(src, /rootID: runContext\.rootId/);
  assert.match(src, /taskID: runContext\.taskId/);
  assert.match(src, /nodeId: runContext\.nodeId/);
  assert.match(src, /useWorkflowAuthoringReview\(authoring, \{ rootID: runContext\.rootId, taskID: runContext\.taskId, nodeId: runContext\.nodeId \}\)/);
  assert.match(src, /WorkflowAuthoringPanel/);
  assert.match(src, /onApplied=/);
  assert.match(src, /editor\.reload\(\)/);
});

test("i18n：新键在两个 locale 都在", () => {
  for (const locale of ["zh-CN-tasks.ts", "en-US-tasks.ts"]) {
    const src = read(`src/i18n/locales/${locale}`);
    assert.match(src, /"task\.runView\.editUntriggered"/);
    assert.match(src, /"task\.workflowRunEditor\.title"/);
    assert.match(src, /"task\.workflowRunEditor\.conflict"/);
    assert.match(src, /"task\.workflowRunEditor\.frozenHint"/);
  }
});