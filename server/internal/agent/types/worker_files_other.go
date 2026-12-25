//go:build !linux

package types

import "context"

func (l *WorkerLease) fileOperation(context.Context, string, *string) (string, error) {
	return "", ErrWorkerBoundaryUnsupported
}
