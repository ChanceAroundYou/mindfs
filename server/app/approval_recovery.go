package app

import (
	"context"
	"mindfs/server/internal/mindfs"
)

// Never dispatch on startup: the remote side may already have committed.
func recoverPendingAskApprovalExecutions(ctx context.Context, l *mindfs.PendingAskApprovalLifecycle) error {
	_, err := l.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "审批执行中断，结果未知，请核实目标状态")
	return err
}
