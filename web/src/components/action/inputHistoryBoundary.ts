// Compare rendered lines so that soft wraps and explicit line breaks behave alike.
export function isInputHistoryBoundary(editor: HTMLElement, direction: "previous" | "next"): boolean {
  const selection = editor.ownerDocument.getSelection();
  if (!selection?.isCollapsed || !selection.rangeCount || !editor.contains(selection.anchorNode)) return false;
  const caret = selection.getRangeAt(0);
  const content = caret.cloneRange();
  content.selectNodeContents(editor);
  const rects = Array.from(content.getClientRects()).filter(rect => rect.height > 0);
  if (!rects.length) return !editor.textContent;

  let caretRect = caret.getClientRects()[0];
  if (!caretRect?.height && caret.startContainer.nodeType === Node.ELEMENT_NODE) {
    const next = caret.startContainer.childNodes[caret.startOffset];
    const previous = caret.startContainer.childNodes[caret.startOffset - 1];
    if (next || previous) {
      const adjacent = caret.cloneRange();
      adjacent.selectNode(next || previous);
      const neighbors = Array.from(adjacent.getClientRects()).filter(rect => rect.height > 0);
      caretRect = next ? neighbors[0] : neighbors[neighbors.length - 1];
    }
  }
  if (!caretRect?.height) return false;
  const middle = (rect: DOMRect) => (rect.top + rect.bottom) / 2;
  const center = middle(caretRect);
  const lineHeight = parseFloat(getComputedStyle(editor).lineHeight) || caretRect.height;
  return !rects.some(rect => direction === "previous"
    ? middle(rect) < center - lineHeight / 2
    : middle(rect) > center + lineHeight / 2);
}
