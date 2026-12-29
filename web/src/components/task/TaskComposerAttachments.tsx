import type React from "react";
import type { RefObject } from "react";
import type { ComposerAttachment, UploadProgress } from "../../shared/uploadTypes";
import { getClipboardImageFiles } from "../editor/pasteSupport";
import { ComposerAttachmentStrip } from "../editor/ComposerAttachmentStrip";

export function handleTaskComposerPaste(event: React.ClipboardEvent<HTMLDivElement>, disabled: boolean, onAttach?: (files: File[]) => void) {
  if (disabled || !onAttach) return;
  const imageFiles = getClipboardImageFiles(event);
  if (!imageFiles.length) return;
  event.preventDefault();
  onAttach(imageFiles);
}

export function TaskComposerAttachments({ attachments, uploadProgress, disabled, onRemove, onCancelUpload, inputRef, onChange, inputTestId, notice }: {
  attachments: ComposerAttachment[];
  uploadProgress?: UploadProgress | null;
  disabled: boolean;
  onRemove: (id: string) => void;
  onCancelUpload?: () => void;
  inputRef: RefObject<HTMLInputElement | null>;
  onChange?: React.ChangeEventHandler<HTMLInputElement>;
  inputTestId?: string;
  notice?: React.ReactNode;
}) {
  return <>
    {attachments.length > 0 && notice}
    <ComposerAttachmentStrip attachments={attachments} uploadProgress={uploadProgress} disabled={disabled} onRemove={onRemove} onCancelUpload={onCancelUpload} />
    {onChange && <input ref={inputRef} data-testid={inputTestId} type="file" multiple style={{ display: "none" }} onChange={onChange} />}
  </>;
}
