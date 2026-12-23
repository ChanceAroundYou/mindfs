const FILE_TREE_EXPANDED = "mindfs:file-tree-expanded";
const SESSION_TREE_EXPANDED = "mindfs:session-tree-expanded";

export function announceFileTreeExpanded(): void {
  if (typeof window !== "undefined") window.dispatchEvent(new Event(FILE_TREE_EXPANDED));
}

export function announceSessionTreeExpanded(): void {
  if (typeof window !== "undefined") window.dispatchEvent(new Event(SESSION_TREE_EXPANDED));
}

export function onFileTreeExpanded(handler: () => void): () => void {
  if (typeof window === "undefined") return () => {};
  window.addEventListener(FILE_TREE_EXPANDED, handler);
  return () => window.removeEventListener(FILE_TREE_EXPANDED, handler);
}

export function onSessionTreeExpanded(handler: () => void): () => void {
  if (typeof window === "undefined") return () => {};
  window.addEventListener(SESSION_TREE_EXPANDED, handler);
  return () => window.removeEventListener(SESSION_TREE_EXPANDED, handler);
}
