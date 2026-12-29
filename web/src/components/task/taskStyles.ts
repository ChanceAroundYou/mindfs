import { isTaskRequiringAttention, taskStatusFillColor } from "../../app/appTask";
import type { KanbanTask } from "../../shared/taskTypes";
import type React from "react";
import { DEFAULT_NODE_COLOR } from "../../shared/nodePalette";
import { hexToRgba } from "../../shared/hexToRgba";

export function taskCardSurfaceStyle(task: KanbanTask, selected = false): React.CSSProperties {
  const tone = task.status === "cancelled" && task.last_error ? "var(--status-bad)"
    : isTaskRequiringAttention(task) ? "var(--status-warn)"
    : taskStatusFillColor(task.status || "");
  return workspaceCardSurfaceStyle(tone, selected);
}

export function workspaceCardSurfaceStyle(tone: string, selected = false): React.CSSProperties {
  return {
    position: "relative",
    minWidth: 0,
    padding: "8px 10px 5px",
    border: `1px solid color-mix(in srgb, ${tone} 36%, var(--menu-bg))`,
    borderRadius: "8px",
    background: `color-mix(in srgb, var(--accent-color) ${selected ? 10 : 4}%, var(--menu-bg))`,
    boxShadow: selected ? "0 0 0 2px var(--pr-accent, var(--accent-color))" : "0 1px 2px rgba(15, 23, 42, 0.06)",
    cursor: "pointer",
  };
}

export function taskCardIconButtonStyle(tone: "default" | "accent" | "success" | "danger" | "warning" = "default"): React.CSSProperties {
  return {
    width: "22px",
    height: "22px",
    border: "none",
    borderRadius: "6px",
    background: "transparent",
    color: tone === "accent" ? "var(--accent-color)" : tone === "success" ? "var(--status-ok-text)" : tone === "danger" ? "var(--status-bad-text)" : tone === "warning" ? "var(--status-warn-text)" : "var(--text-secondary)",
    display: "inline-flex",
    alignItems: "center",
    justifyContent: "center",
    cursor: "pointer",
    padding: 0,
  };
}



/**
 * 任务相关界面里相邻控件的统一间距：卡片动作行、详情 header 的动作键之间、
 * 动作键与关闭键之间、编辑键与任务名之间，全部取这一条。
 *
 * 距上一轮统一后动作键之间是 gap 0，22px 的透明底盒子挨在一起时，图标之间
 * 只剩盒子内边距，视觉上挤成一坨；而关闭键和编辑键又各自离 8px，同一行里
 * 出现三种节奏。取 4px 与卡片左侧会话键那排一致，换行时行距也跟着它走。
 */
export const TASK_CONTROL_GAP = 4;

/**
 * 动作语义档位 → 图标键外观。卡片与详情 header 都走这一条，
 * 免得「完成」在一处是绿、另一处是蓝。
 *
 * flexShrink: 0 是给间距让路的：行容器加了 gap 之后，窄卡上按钮原本会被
 * 压窄（22px 是图标盒子的尺寸，不该随容器收缩），这里禁掉压缩。
 */
export function taskActionIconStyle(tone: "default" | "primary" | "success" | "warn"): React.CSSProperties {
  return {
    ...taskCardIconButtonStyle(
      tone === "primary" ? "accent" : tone === "success" ? "success" : tone === "warn" ? "danger" : "default",
    ),
    flexShrink: 0,
  };
}



// 2026-10-16（用户要求「其他小图标再做小一号，和 worktree 差不多大」）：
// 盒子 18→14、圆角 5→4，对齐 14px 高的 worktree 标签。
//
// 里面的图标是 14/15/16 三种固定尺寸的 SVG，且 renderToolIcon 那套还被工具卡共用
// （不能改源头），所以缩小只能落在图标外面 —— 见 taskAuxIconScaleStyle，
// 由各徽标调用点套一层。**不能**把缩放写在这里：attention 的脉冲动画本身就是
// transform: scale(1→1.08)（index.css 的 mindfs-task-ask-user-pulse），
// 动画会盖掉这里的 transform，问号会一边脉冲一边跳回原尺寸。
export function taskAuxBadgeStyle(attention = false): React.CSSProperties {
  return {
    width: "14px",
    height: "14px",
    display: "inline-flex",
    alignItems: "center",
    justifyContent: "center",
    borderRadius: "4px",
    background: attention ? "rgba(239, 68, 68, 0.10)" : "transparent",
    color: "var(--text-secondary)",
    animation: attention ? "mindfs-task-ask-user-pulse 2.2s ease-in-out infinite" : "none",
  };
}

// 徽标图标缩到盒子内（16px → 12px）。transform 不占流，盒子的 14px 布局宽度不变，
// 相邻徽标与行高都不受影响。
export function taskAuxIconScaleStyle(): React.CSSProperties {
  return {
    display: "inline-flex",
    transform: "scale(0.75)",
  };
}



// 三档：enabled（有活着的 worktree）/ finished（建过、目录已经不在 = 已收尾）/
// none（本来就没开，或从来没建成）。
//
// 曾经有第五档 missing（开过、目录被删了，红色警报）。2026-10-05 删掉：目录消失
// 是「已收尾」的金标准 —— 没有目录就既没有树可执行、也没有树可拆，红色警报承诺的
// 「点重建恢复后再执行」在收完尾的任务上根本无从兑现，实测 14 个历史任务全挂这个。
// 阶段模型删除后也没有 finishing 档了：收尾不再追加「收尾段」，而是起一个普通回合，
// 任务状态自己就是 running；再点一次收尾是幂等的，不会再点出第二份活。
export type WorktreeTagState = "enabled" | "finished" | "none";

// 会话与任务共用三态配色。开关只复用胶囊外观，保留各自的触控尺寸。
export function worktreePillStyle(state: WorktreeTagState): React.CSSProperties {
  const fill = state === "enabled" ? "var(--status-ok)"
    : state === "finished" ? "var(--text-secondary)" : "var(--status-warn)";
  const text = state === "enabled" ? "var(--status-ok-text)"
    : state === "finished" ? "var(--text-secondary)" : "var(--status-warn-text)";
  return {
    color: text,
    border: `1px solid color-mix(in srgb, ${fill} 34%, transparent)`,
    background: `color-mix(in srgb, ${fill} 10%, transparent)`,
    borderRadius: "4px",
    whiteSpace: "nowrap",
  };
}

export function taskWorktreeTagStyle(state: WorktreeTagState): React.CSSProperties {
  return {
    ...worktreePillStyle(state),
    flex: "0 0 auto",
    marginLeft: "auto",
    display: "inline-flex",
    alignItems: "center",
    gap: "1px",
    fontSize: "10px",
    fontWeight: 700,
    lineHeight: "12px",
    padding: state === "enabled" ? "0 4px" : "0 3px 0 2px",
  };
}

// 消息/提醒类小胶囊（原 activityMetaPillStyle，活动流退役后随卡面样式收编）。
// 任务卡摘要行与对话流共用一个尺寸口径。
export const taskMetaPillStyle: React.CSSProperties = {
  display: "inline-flex",
  alignItems: "center",
  gap: "3px",
  border: "1px solid var(--border-subtle, rgba(148, 163, 184, 0.35))",
  borderRadius: 999,
  padding: "1px 6px",
  fontSize: 10,
  fontWeight: 700,
  lineHeight: 1.5,
  color: "var(--text-secondary)",
};

// 无效 hex 的兜底色 = local 节点色。预先展开成 rgb 分量，避免递归解析。
export function taskReplyPulseStyle(color?: string | null): React.CSSProperties {
  const c = String(color || DEFAULT_NODE_COLOR).trim() || DEFAULT_NODE_COLOR;
  return {
    position: "absolute",
    top: "6px",
    right: "6px",
    width: "8px",
    height: "8px",
    borderRadius: "999px",
    boxSizing: "border-box",
    border: `1.5px solid ${c}`,
    background: c,
    animation: "mindfs-bound-pulse 2.2s ease-in-out infinite",
    boxShadow: `0 0 0 1.5px ${hexToRgba(c, 0.14)}`,
    pointerEvents: "none",
  };
}
