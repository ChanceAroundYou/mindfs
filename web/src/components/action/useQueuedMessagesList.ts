import { confirmDialog } from "../../services/dialog";
import React, { useCallback, useEffect, useState } from "react";
import { type QueuedMessageInfo } from "./actionTypes";

export type QueuedMessagesListProps = {
  queuedMessages: QueuedMessageInfo[];
  sessionAgent?: string;
  accentColorRaw: string;
  isMobile: boolean;
  onRemove: (id: string) => void | Promise<void>;
  onUpdate: (id: string, content: string) => void | Promise<void>;
  onSteer: (id: string, token: string) => void | Promise<void>;
  onSendNow: (id: string) => void | Promise<void>;
};

export function useQueuedMessagesList({
  queuedMessages,
  onUpdate,
}: QueuedMessagesListProps) {
  // A queued item can disappear while the confirmation dialog is open.
  const pending = React.useRef<{ id: string } | null>(null);
  useEffect(() => {
    if (!queuedMessages.some(item => item.id === pending.current?.id)) pending.current = null;
  }, [queuedMessages]);
  useEffect(() => () => { pending.current = null; }, []);
  const askToSend = async (id: string, message: string) => {
    if (pending.current !== null) return false;
    const request = { id };
    pending.current = request;
    try {
      return await confirmDialog({ message, danger: true }) && pending.current === request;
    } finally {
      if (pending.current === request) pending.current = null;
    }
  };

  const [editingQueueId, setEditingQueueId] = useState<string | null>(null);
  const [editingQueueText, setEditingQueueText] = useState("");

  const startEdit = useCallback((item: QueuedMessageInfo) => {
    setEditingQueueId(item.id);
    setEditingQueueText(item.content || "");
  }, []);

  const latestEdit = React.useRef({ editingQueueId, editingQueueText });
  latestEdit.current = { editingQueueId, editingQueueText };
  const saveEdit = useCallback(async () => {
    const queueId = editingQueueId;
    const nextText = editingQueueText.trim();
    if (!queueId || !nextText) return;
    try {
      await onUpdate(queueId, nextText);
    } catch {
      // Keep the editor and its text available for retry after a failed request.
      return;
    }
    if (latestEdit.current.editingQueueId !== queueId || latestEdit.current.editingQueueText !== editingQueueText) return;
    setEditingQueueId(null);
    setEditingQueueText("");
  }, [editingQueueId, editingQueueText, onUpdate]);

  const cancelEdit = useCallback(() => {
    setEditingQueueId(null);
    setEditingQueueText("");
  }, []);

  useEffect(() => {
    if (!editingQueueId) return;
    if (!queuedMessages.some((item) => item.id === editingQueueId && (!item.steer_state || item.steer_state === "rejected"))) {
      cancelEdit();
    }
  }, [cancelEdit, editingQueueId, queuedMessages]);

  return {
    askToSend,
    editingQueueId,
    editingQueueText,
    setEditingQueueText,
    startEdit,
    saveEdit,
    cancelEdit,
  };
}
