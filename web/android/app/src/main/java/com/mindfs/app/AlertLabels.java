package com.mindfs.app;

/** 通知标题里的状态词：任务完成 / 会话完成必须能一眼区分，任务失败/取消也不冒充完成。 */
final class AlertLabels {
    private AlertLabels() {}

    static String statusLabel(String alertKind, boolean taskSession, String completionKind) {
        if ("awaiting".equals(alertKind)) {
            return taskSession ? "任务需要你回答" : "会话需要你回答";
        }
        if (completionKind != null && completionKind.startsWith("task:")) {
            String status = completionKind.substring("task:".length());
            if ("fail".equals(status)) return "任务失败";
            if ("cancelled".equals(status)) return "任务已取消";
            return "任务完成";
        }
        return "会话完成";
    }
}