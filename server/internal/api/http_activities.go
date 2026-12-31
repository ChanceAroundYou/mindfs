package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"mindfs/server/internal/mindfs"
)

// 任务活动运行时的遗留共享件。/api/tasks/{id}/activities 的运行时路由
// （列表 / 创建 / 单条 / 作答）已随 Activity 退役删除：对话真值是
// message_queue（入口 /api/tasks/{id}/messages），问题作答统一走
// pending-asks 入口。这里只保留仍被其他入口使用的常量与错误映射；
// task_activities 的历史数据迁移读路径不在本文件。

const maxActivityRequestBytes = 1 << 20

var activityWorkflowChoices = []string{
	mindfs.CommentWorkflowChoiceEmpty,
	mindfs.CommentWorkflowChoiceSpecified,
	mindfs.CommentWorkflowChoiceDisabled,
}

func taskActivityRootID(r *http.Request) string {
	if rootID := strings.TrimSpace(r.URL.Query().Get("root_id")); rootID != "" {
		return rootID
	}
	return strings.TrimSpace(r.URL.Query().Get("root"))
}

// respondActivityError maps activity service/store errors onto HTTP status
// codes. "Not found" is the only ambiguous one: both the task lookup and the
// activity lookup surface sql.ErrNoRows or ErrActivityNotFound.
func respondActivityError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, mindfs.ErrEmptyActivityBody):
		respondError(w, http.StatusBadRequest, err)
	case errors.Is(err, mindfs.ErrActivityNotFound), errors.Is(err, sql.ErrNoRows):
		respondError(w, http.StatusNotFound, err)
	case strings.Contains(err.Error(), "invalid workflow_choice"),
		strings.Contains(err.Error(), "workflow_version_id required"):
		respondError(w, http.StatusBadRequest, err)
	default:
		respondError(w, http.StatusInternalServerError, err)
	}
}
