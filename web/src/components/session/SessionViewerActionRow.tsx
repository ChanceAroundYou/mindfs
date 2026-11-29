import React from "react";
import type { ReactNode } from "react";

/**
 * 会话消息流里「轮次控件行」的统一骨架。
 *
 * 所有已完成轮的控件行、以及消息流最后一行（等待提示 / 最新轮控件）都走这里：
 * 左侧是轮次相关内容，右侧槽位只在最后一轮传入状态条；历史轮不传，因此结构相同、
 * 只有右侧内容不同。没有可接管的尾轮时左槽可以为空，右槽仍按同一骨架居右。
 * 左右槽之间至少留 4px，两槽都裁掉
 * 溢出内容；窄屏下先收缩右侧状态条，左侧复制/fork/时间控件保持原宽，不会被挤掉或裁切。
 * 行本身用相对定位 + z-index 压在时间线内容之上，避免上一块的绝对定位层盖住控件。行本身不设最小高度、内边距或
 * 额外纵向占位 —— 上下间距只由 `marginTop`（由 `turnFooterMarginTop` 按上一行类型决定）
 * 与固定的 4px 下边距控制，保证尾行和普通轮次控件行逐像素一致。
 */
export type SessionViewerActionRowProps = {
  left?: ReactNode;
  right?: ReactNode;
  marginTop?: string;
  testId?: string;
};

export function SessionViewerActionRow({
  left,
  right,
  marginTop = "0",
  testId = "session-action-row",
}: SessionViewerActionRowProps) {
  return (
    <div
      data-testid={testId}
      style={{
        display: "flex",
        flexWrap: "nowrap",
        alignItems: "center",
        gap: "4px",
        lineHeight: "16px",
        width: "100%",
        minWidth: 0,
        boxSizing: "border-box",
        position: "relative",
        zIndex: 1,
        marginTop,
        marginBottom: "4px",
      }}
    >
      {left ? (
        <div
          data-testid={`${testId}-left`}
          style={{
            display: "flex",
            alignItems: "center",
            minWidth: 0,
            flex: "0 0 auto",
            flexShrink: 0,
            overflow: "hidden",
          }}
        >
          {left}
        </div>
      ) : null}
      {right ? (
        <div
          data-testid={`${testId}-right`}
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "flex-end",
            flexShrink: 1,
            minWidth: 0,
            overflow: "hidden",
            marginLeft: "auto",
          }}
        >
          {right}
        </div>
      ) : null}
    </div>
  );
}
