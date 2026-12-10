import React from "react";
import { Handle, Position } from "@xyflow/react";
import { WorkflowNodeIcon } from "./WorkflowNodeIcons";
import type { WorkflowNodeKind } from "../../shared/workflowModel";

export type WorkflowNodeData = {
  label: string;
  kind: WorkflowNodeKind;
  /** run 模式：已触发（或所在 Loop 已冻结）→ 只读，视觉上要一眼可辨。 */
  locked?: boolean;
};

export function WorkflowNode({ data }: { data: WorkflowNodeData }) {
  return (
    <>
      <Handle type="target" position={Position.Left} />
      <div
        data-testid={data.locked ? "workflow-node-frozen" : undefined}
        data-frozen={data.locked ? "true" : undefined}
        style={{ display: "flex", alignItems: "center", gap: "8px" }}
      >
        <WorkflowNodeIcon kind={data.kind} size={18} />
        <span>{data.label}</span>
        {data.locked ? <FrozenLockBadge /> : null}
      </div>
      <Handle type="source" position={Position.Right} />
    </>
  );
}

// 冻结标记：小锁徽章。未触发节点没有它，保持原样。
function FrozenLockBadge() {
  return (
    <svg width="12" height="12" viewBox="0 0 16 16" aria-hidden style={{ opacity: 0.75, flexShrink: 0 }}>
      <path d="M5 7V4.5a3 3 0 0 1 6 0V7" fill="none" stroke="currentColor" strokeWidth="1.6" />
      <rect x="3.5" y="7" width="9" height="6.5" rx="1.2" fill="currentColor" />
    </svg>
  );
}

// 用于注册自定义节点类型
export const nodeTypes = {
  workflowNode: WorkflowNode,
};
