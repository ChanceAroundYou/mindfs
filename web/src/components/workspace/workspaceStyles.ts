// 项目使用节点原色。任务卡与看板共享底色、状态边框和动作栏。
import type React from "react";

export const workspaceRootStyle: React.CSSProperties = {
  // 铺满：以前写死 maxHeight: calc(100dvh - 148px)，那 148px 猜的是 ActionBar
  // 高度 + 安全区，和真实值对不上，内容一少底部就空一大截。高度交给 flex 链。
  flex: 1,
  overflowY: "auto",
  // 刻意不带内边距：外层 DefaultListView 的 topContent 包裹层已经给了
  // （移动端 16/16/0，桌面 8/16/24）。这里原来还有一层 12px，两层叠加让工作台的
  // 边距和看板对不上——底边尤其宽出一截。去掉之后两个视图只由包裹层一处决定。
  display: "flex",
  flexDirection: "column",
  gap: "10px",
  minHeight: 0,
};

/** 工具栏右侧动作区（新建任务 + 刷新）。整体贴右，内部两个键自然紧贴。 */
export const workspaceToolbarActionsStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: "6px",
  marginLeft: "auto",
};

export const workspaceEmptyTextStyle: React.CSSProperties = {
  fontSize: "12px",
  color: "var(--text-secondary)",
};

export const workspaceFilterButtonStyle = (active: boolean): React.CSSProperties => ({
  height: "22px",
  borderRadius: "6px",
  border: "1px solid var(--border-color)",
  background: active ? "var(--node-row-selected-bg)" : "transparent",
  color: active ? "var(--text-color)" : "var(--text-secondary)",
  padding: "0 9px",
  fontSize: "11px",
  fontWeight: 700,
  cursor: "pointer",
  whiteSpace: "nowrap",
});
