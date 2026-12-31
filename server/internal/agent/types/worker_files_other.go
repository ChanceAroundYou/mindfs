//go:build !linux

package types

import "context"

func (l *WorkerLease) fileOperation(context.Context, string, *string) (string, error) {
	return "", ErrWorkerBoundaryUnsupported
}

func ManagedTextFile(context.Context, string, string, *string, func() error, func(func() error) error) (string, error) {
	return "", ErrWorkerBoundaryUnsupported
}

func CreateManagedTextFile(context.Context, string, string, *string, func() error, func(func() error) error) (string, error) {
	return "", ErrWorkerBoundaryUnsupported
}
