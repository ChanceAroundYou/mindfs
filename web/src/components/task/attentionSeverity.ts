/**
 * 提醒的紧急程度：后端只写 info/warning/error，空串与未知值都按 info
 * （保留旧数据的默认语义，卡片入口统一配色）。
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
