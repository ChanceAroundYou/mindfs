/**
 * 任务提醒（attention）的紧急程度判据与配色。
 *
 * 从已退役的 ActivityMessage 里搬出来：任务卡摘要行仍要按 severity 画提醒点，
 * 但活动流本身已删除，判据不能挂在消息组件上。
 */

/**
 * 提醒的紧急程度：后端只写 info/warning/error，空串与未知值都按 info
 * （旧数据没有 severity 列，不该被画成告警色）。
 */
export function normalizeAttentionSeverity(severity: string | undefined): "info" | "warning" | "error" {
  switch ((severity || "").trim().toLowerCase()) {
    case "warning":
      return "warning";
    case "error":
      return "error";
    default:
      return "info";
  }
}

/**
 * 紧急程度 → 颜色。info 沿用次要文字色；warning/error 用全局状态色，
 * 与任务状态同一套 token，不另造配色。
 */
export function attentionSeverityColor(severity: string | undefined): string {
  switch (normalizeAttentionSeverity(severity)) {
    case "warning":
      return "var(--status-warn-text)";
    case "error":
      return "var(--status-bad-text)";
    default:
      return "var(--text-secondary)";
  }
}
