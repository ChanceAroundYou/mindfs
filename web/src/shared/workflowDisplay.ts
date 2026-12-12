// 工作流的展示名。
//
// 活动上存的是 `workflow_version_id`，格式为 `<workflowID>:v<N>`（已发布版本，
// 例如 `workflow-blank:v1`）或 `<workflowID>:draft-r<N>`（草稿，例如
// `workflow-blank:draft-r2`）。界面上只该出现用户起的名字，版本/草稿标识是
// 内部引用，不展示。

function workflowVersionWorkflowID(versionId: string | undefined): string {
  return `${versionId || ""}`.replace(/:v\d+$|:draft-r\d+$/, "");
}

export function workflowDisplayName(
  versionId: string | undefined,
  names: Record<string, string> | null | undefined,
): string {
  const id = workflowVersionWorkflowID(versionId);
  if (!id || !names) return "";
  return `${names[id] || ""}`.trim();
}