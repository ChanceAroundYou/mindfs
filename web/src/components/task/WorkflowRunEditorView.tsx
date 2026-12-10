// run 模式的工作流编辑器：只编辑运行中 workflow run 里尚未触发的节点/边。
// 已触发节点（含冻结 Loop 的内层）在画布上只读；保存走
// `PUT /api/tasks/{id}/workflow-run` 的整数 revision CAS，冲突时保留本地编辑、
// 重拉 revision 后允许重试。与草稿模式（WorkflowDraftEditor 的 draft/create）
// 是两个页面：不经过草稿生命周期 API，也不动草稿库。
import React, { useEffect, useState } from "react";
import { useI18n } from "../../i18n/index";
import { useResponsive } from "../../hooks/useResponsive";
import { useBackLayer } from "../../hooks/useBackLayer";
import { panelButtonStyle, panelSurfaceStyle } from "../shell/PanelShell";
import { WorkflowCanvas } from "./WorkflowCanvas";
import { WorkflowAuthoringPanel } from "./WorkflowAuthoringPanel";
import { useWorkflowAuthoring } from "./useWorkflowAuthoring";
import { useWorkflowAuthoringReview } from "./useWorkflowAuthoringReview";
import { useWorkflowRunEditor, type WorkflowRunEditorTarget } from "./useWorkflowRunEditor";
import { authoringPanelExpanded } from "./workflowEditorLayout";
import { CloseIcon } from "./WorkflowNodeIcons";
import type { AgentStatus } from "../../shared/agentTypes";

const canvasActionStyle: React.CSSProperties = { height: 22, padding: "0 8px", fontSize: 11 };

export type WorkflowRunEditorViewProps = {
  runContext: WorkflowRunEditorTarget;
  onClose: () => void;
  agents?: AgentStatus[];
};

export function WorkflowRunEditorView({ runContext, onClose, agents = [] }: WorkflowRunEditorViewProps) {
  const { t } = useI18n();
  const { isMobile } = useResponsive();
  const editor = useWorkflowRunEditor(runContext);
  const authoring = useWorkflowAuthoring();
  const review = useWorkflowAuthoringReview(authoring, { rootID: runContext.rootId, taskID: runContext.taskId, nodeId: runContext.nodeId });
  const [instruction, setInstruction] = useState("");
  const [authoringOpen, setAuthoringOpen] = useState(false);
  useBackLayer(true, onClose);

  const runId = editor.run?.id ?? "";
  const revisionText = editor.revision > 0 ? String(editor.revision) : "";
  const observeRevision = authoring.observeRevision;

  // AI 提案基于当前 revision；run 被别人推进后旧提案标记冲突，提示重新生成。
  useEffect(() => {
    if (!runId || !revisionText) return;
    observeRevision({ scope: "run", resourceID: runId, revision: revisionText });
  }, [runId, revisionText, observeRevision]);

  // 本地编辑发生与否：本地图与服务端快照不再一致。
  const dirty = Boolean(
    editor.graph && editor.run &&
    JSON.stringify(editor.graph) !== JSON.stringify(editor.run.graph ?? { nodes: [], edges: [] }),
  );

  const generate = (text?: string) => {
    const instructionText = (text ?? instruction).trim();
    if (!runId || !instructionText) return;
    setInstruction(instructionText);
    void authoring.generate({
      scope: "run",
      resourceID: runId,
      revision: revisionText,
      instruction: instructionText,
      rootID: runContext.rootId,
      taskID: runContext.taskId,
      nodeId: runContext.nodeId,
    }).then((result) => {
      if (result.conflictRevision) void editor.reload();
    });
  };

  const authoringExpanded = authoringPanelExpanded({
    isMobile,
    open: authoringOpen,
    createMode: false,
    hasProposal: !!authoring.state.proposal,
    hasError: !!authoring.state.error,
  });

  return (
    <div data-testid="workflow-run-editor" style={{ display: "flex", flexDirection: "column", height: isMobile ? "auto" : "100%", minHeight: isMobile ? "100%" : 0, gap: 10, padding: isMobile ? 8 : 12 }}>
      <div style={{ display: "flex", gap: 8, alignItems: "center", justifyContent: "space-between" }}>
        <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap", minWidth: 0 }}>
          <span style={{ fontSize: 14, fontWeight: 600 }}>{t("task.workflowRunEditor.title")}</span>
          {runId ? (
            <span data-testid="workflow-run-editor-run-id" style={{ fontSize: 11, color: "var(--text-secondary)" }}>
              run {runId.slice(0, 8)} · r{editor.revision}
            </span>
          ) : null}
        </div>
        <button
          type="button"
          onClick={onClose}
          style={{ ...panelButtonStyle("secondary"), padding: "4px 10px", minWidth: "unset", fontSize: 14, display: "flex", alignItems: "center" }}
          title={t("task.workflowEditor.close")}
        >
          <CloseIcon size={14} />
        </button>
      </div>
      <div style={{ fontSize: 11, color: "var(--text-secondary)" }}>{t("task.workflowRunEditor.frozenHint")}</div>
      {editor.conflict ? (
        <div
          data-testid="workflow-run-editor-conflict"
          role="alert"
          style={{ ...panelSurfaceStyle(), padding: "8px 10px", fontSize: 12, color: "var(--danger-color, #ef4444)", display: "flex", gap: 8, alignItems: "center" }}
        >
          <span style={{ flex: 1 }}>
            {t("task.workflowRunEditor.conflict", { revision: editor.conflict.currentRevision ?? "?" })}
          </span>
          <button
            type="button"
            data-testid="workflow-run-editor-conflict-dismiss"
            onClick={editor.dismissConflict}
            style={{ ...panelButtonStyle("secondary"), padding: "2px 8px", minWidth: "unset", fontSize: 12 }}
          >
            ×
          </button>
        </div>
      ) : null}
      {editor.error ? <div role="alert" style={{ fontSize: 12, color: "var(--danger-color, #ef4444)" }}>{editor.error}</div> : null}
      {editor.graph ? (
        <div style={{ flex: 1, minWidth: 0, minHeight: 0, overflow: isMobile ? "visible" : "auto", display: "flex", flexDirection: "column", gap: 10 }}>
          <WorkflowAuthoringPanel
            isMobile={isMobile}
            expanded={authoringExpanded}
            onToggle={() => setAuthoringOpen((open) => !open)}
            createMode={false}
            instruction={instruction}
            onInstructionChange={setInstruction}
            resetKey={runId}
            onGenerate={generate}
            generating={authoring.state.phase === "generating"}
            dirty={dirty}
            authoring={authoring}
            review={review}
            onApplied={() => {
              // 提案应用到 run 图后重拉：revision 前进，冻结集合随之刷新。
              void editor.reload();
            }}
          />
          <WorkflowCanvas
            draftId={runId || "run"}
            graph={editor.graph}
            dirty={dirty}
            onChange={editor.setGraph}
            lockedNodeIDs={editor.frozenNodeIDs}
            agents={agents}
            actions={
              <>
                <button
                  type="button"
                  data-testid="workflow-run-save"
                  disabled={editor.saving || !dirty}
                  onClick={() => void editor.save()}
                  style={{ ...panelButtonStyle("primary"), ...canvasActionStyle, opacity: editor.saving || !dirty ? 0.5 : 1 }}
                >
                  {editor.saving ? t("task.workflowEditor.saving") : t("task.workflowEditor.save")}
                </button>
                <button
                  type="button"
                  data-testid="workflow-run-revert"
                  disabled={editor.saving || !dirty}
                  onClick={() => void editor.reload()}
                  style={{ ...panelButtonStyle("secondary"), ...canvasActionStyle, opacity: editor.saving || !dirty ? 0.5 : 1 }}
                >
                  {t("task.workflowEditor.revert")}
                </button>
              </>
            }
          />
        </div>
      ) : editor.loading ? (
        <div>{t("task.runTimeline.loading")}</div>
      ) : null}
    </div>
  );
}