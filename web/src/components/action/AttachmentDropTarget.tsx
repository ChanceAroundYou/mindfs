import { useEffect, useState, type RefObject } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../../i18n";
import { projectAccentStyle } from "../../shared/styles";
import "./attachmentDropTarget.css";

const SCOPE = "[data-chat-drop-scope]";
const TARGET = "[data-chat-drop-target]";

export function AttachmentDropTarget({ composerRef, desktop, enabled, append, accent, draftKey }: {
  composerRef: RefObject<HTMLDivElement | null>;
  desktop: boolean;
  enabled: boolean;
  append: (files: File[]) => void;
  accent?: string | null;
  draftKey: string;
}) {
  const { t } = useI18n();
  const [active, setActive] = useState<{ target: Element; draftKey: string } | null>(null);

  useEffect(() => {
    const composer = composerRef.current;
    if (!composer || !desktop) return;
    const scope = composer.closest<HTMLElement>(SCOPE) ?? composer;
    let activeTarget: Element | null = null;
    const targetAt = (target: EventTarget | null) => {
      const element = target instanceof Element ? target.closest(TARGET) : null;
      return element && (element.closest(SCOPE) ?? composer) === scope && scope.contains(element) ? element : null;
    };
    const clear = () => {
      if (!activeTarget) return;
      activeTarget = null;
      setActive(null);
    };
    const onOver = (event: DragEvent) => {
      if (!event.dataTransfer?.types.includes("Files")) return;
      const target = targetAt(event.target);
      if (!target) {
        clear();
        return;
      }
      event.preventDefault();
      event.dataTransfer.dropEffect = enabled ? "copy" : "none";
      if (enabled && activeTarget !== target) {
        activeTarget = target;
        setActive({ target, draftKey });
      }
    };
    const onLeave = (event: DragEvent) => {
      if (!activeTarget) return;
      if (event.relatedTarget) {
        if (!targetAt(event.relatedTarget)) clear();
        return;
      }
      const underPointer = scope.ownerDocument.elementFromPoint(event.clientX, event.clientY);
      if (!targetAt(underPointer)) clear();
    };
    const onDrop = (event: DragEvent) => {
      clear();
      if (!targetAt(event.target) || !event.dataTransfer?.types.includes("Files")) return;
      event.preventDefault();
      event.stopPropagation();
      if (enabled) append(Array.from(event.dataTransfer.files));
    };
    scope.addEventListener("dragenter", onOver, true);
    scope.addEventListener("dragover", onOver, true);
    scope.addEventListener("dragleave", onLeave, true);
    scope.addEventListener("drop", onDrop, true);
    window.addEventListener("dragend", clear);
    window.addEventListener("blur", clear);
    return () => {
      scope.removeEventListener("dragenter", onOver, true);
      scope.removeEventListener("dragover", onOver, true);
      scope.removeEventListener("dragleave", onLeave, true);
      scope.removeEventListener("drop", onDrop, true);
      window.removeEventListener("dragend", clear);
      window.removeEventListener("blur", clear);
      clear();
    };
  }, [append, composerRef, desktop, draftKey, enabled]);

  if (!desktop || !enabled || active?.draftKey !== draftKey || !active.target.isConnected) return null;
  return createPortal(
    <div className="chat-attachment-drop" style={projectAccentStyle(accent)}>
      <span role="status">{t("action.dropAttachments")}</span>
    </div>,
    active.target,
  );
}
