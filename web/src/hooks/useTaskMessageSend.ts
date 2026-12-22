// 任务留言发送的逻辑层：附件上传 + POST /api/tasks/{id}/messages。
//
// 发送后不做乐观合并：留言进的是后端统一队列（可能排队、可能直接派发），
// 真实形态由队列拉取与转录刷新补齐（useTaskMessageQueue / useTaskTranscript），
// 前端不猜它落在哪。失败时错误原样上抛，草稿与附件由调用方保留。
import { useCallback, useRef, useState } from "react";
import type { ComposerAttachment, UploadProgress } from "../shared/uploadTypes";
import {
  fileTokenPath,
  formatFileToken,
  isUploadAbortError,
  uploadFiles,
} from "../services/upload";
import { createTaskMessage } from "../services/task/taskMessages";
import type { TaskMessage } from "../shared/taskMessages";

export type TaskMessageSendInput = {
  body: string;
  workflowChoice?: string;
  workflowVersionId?: string;
  agent?: string;
  model?: string;
  effort?: string;
  fastService?: "" | "on" | "off";
  /** 执行档位 mode；落到后端 agent_mode。 */
  mode?: string;
  attachments?: ComposerAttachment[];
};

export type TaskMessageSendState = {
  sending: boolean;
  sendError: string | null;
  uploadProgress: UploadProgress | null;
  cancelUpload: () => void;
  /** 成功返回落库的留言；queued=true 表示还在排队等 Router。 */
  send: (
    taskId: string,
    rootId: string,
    input: TaskMessageSendInput,
    nodeId?: string,
  ) => Promise<{ message: TaskMessage; queued: boolean }>;
};

export function useTaskMessageSend(): TaskMessageSendState {
  const [sending, setSending] = useState(false);
  const [sendError, setSendError] = useState<string | null>(null);
  const [uploadProgress, setUploadProgress] = useState<UploadProgress | null>(null);
  const uploadAbortRef = useRef<AbortController | null>(null);

  const cancelUpload = useCallback(() => {
    uploadAbortRef.current?.abort();
  }, []);

  const send = useCallback<TaskMessageSendState["send"]>(
    async (taskId, rootId, input, nodeId) => {
      try {
        setSending(true);
        setSendError(null);

        let attachmentTokens = "";
        if (input.attachments && input.attachments.length > 0) {
          const controller = new AbortController();
          uploadAbortRef.current = controller;
          try {
            const uploaded = await uploadFiles({
              rootId,
              files: input.attachments.map((attachment) => attachment.file),
              onProgress: setUploadProgress,
              signal: controller.signal,
              nodeId,
            });
            attachmentTokens = uploaded.map((file) => formatFileToken(fileTokenPath(file))).join("\n");
          } finally {
            uploadAbortRef.current = null;
            setUploadProgress(null);
          }
        }

        const payload = [String(input.body || "").trim(), attachmentTokens].filter(Boolean).join("\n");
        const result = await createTaskMessage(
          taskId,
          rootId,
          {
            body: payload,
            workflowChoice: input.workflowChoice,
            workflowVersionId: input.workflowVersionId,
            ...(input.agent ? { agent: input.agent } : {}),
            ...(input.model ? { model: input.model } : {}),
            ...(input.effort ? { effort: input.effort } : {}),
            ...(input.fastService ? { fastService: input.fastService } : {}),
            ...(input.mode ? { agentMode: input.mode } : {}),
          },
          nodeId,
        );
        return result;
      } catch (error) {
        const message = isUploadAbortError(error)
          ? ""
          : error instanceof Error
            ? error.message
            : String(error);
        setSendError(message || null);
        throw error;
      } finally {
        setSending(false);
      }
    },
    [],
  );

  return { sending, sendError, uploadProgress, cancelUpload, send };
}