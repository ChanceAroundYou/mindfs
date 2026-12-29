import { normalizeRelatedSessions } from "../../shared/relatedSessions";
import { useResponsive } from "../../hooks/useResponsive";
import React, { useEffect, useMemo, useRef } from "react";
import type { GitDiffPayload } from "../../services/git";
import {
  buildDiffLines,
  buildSideBySideRows,
  buildUnifiedRows,
} from "../../shared/gitDiffModel";

export type GitDiffViewerProps = {
  diff: GitDiffPayload;
  root?: string | null;
  rootDisplayName?: string | null;
  rootColor?: string | null;
  sideBySide?: boolean;
  onPathClick?: (path: string) => void;
  onSessionClick?: (sessionKey: string) => void;
  onSelectionChange?: (selection: {
    filePath: string;
    text?: string;
    startLine?: number;
    endLine?: number;
  } | null) => void;
};

export function useGitDiffViewer({
  diff,
  onSelectionChange,
}: GitDiffViewerProps) {
  const lines = useMemo(() => buildDiffLines(diff.content), [diff.content]);
  const sideBySideRows = useMemo(() => buildSideBySideRows(lines), [lines]);
  const unifiedRows = useMemo(() => buildUnifiedRows(lines), [lines]);
  const relatedSessions = useMemo(() => normalizeRelatedSessions(diff.file_meta), [diff.file_meta]);
  const displayPath = diff.display_path || diff.path;
  const contentRootRef = useRef<HTMLDivElement | null>(null);
  const { isMobile } = useResponsive();
  const visibleRelatedSessions = relatedSessions.slice(0, isMobile ? 2 : 3);

  useEffect(() => {
    const updateSelection = () => {
      const rootNode = contentRootRef.current;
      if (!onSelectionChange || !rootNode) {
        return;
      }
      const selection = window.getSelection();
      if (!selection || selection.rangeCount === 0 || selection.isCollapsed) {
        onSelectionChange(null);
        return;
      }
      const range = selection.getRangeAt(0);
      if (!rootNode.contains(range.commonAncestorContainer)
        && !rootNode.contains(range.startContainer)
        && !rootNode.contains(range.endContainer)) {
        onSelectionChange(null);
        return;
      }
      const text = selection.toString();
      if (!text.trim()) {
        onSelectionChange(null);
        return;
      }
      const rows = Array.from(rootNode.querySelectorAll<HTMLElement>("[data-line-number]"));
      const lineNumbers = rows
        .filter((row) => {
          try {
            return range.intersectsNode(row);
          } catch {
            return false;
          }
        })
        .map((row) => Number.parseInt(row.dataset.lineNumber || "", 10))
        .filter((value) => Number.isFinite(value));
      const startLine = lineNumbers.length > 0 ? Math.min(...lineNumbers) : undefined;
      const endLine = lineNumbers.length > 0 ? Math.max(...lineNumbers) : undefined;
      onSelectionChange({
        filePath: diff.path,
        text,
        startLine,
        endLine,
      });
    };

    if (!onSelectionChange) {
      return;
    }
    const handleSelectionChange = () => updateSelection();
    document.addEventListener("selectionchange", handleSelectionChange);
    return () => {
      document.removeEventListener("selectionchange", handleSelectionChange);
      onSelectionChange(null);
    };
  }, [diff.path, onSelectionChange]);

  return {
    lines,
    sideBySideRows,
    unifiedRows,
    relatedSessions,
    displayPath,
    contentRootRef,
    isMobile,
    visibleRelatedSessions,
  };
}
