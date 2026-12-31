package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"mindfs/server/internal/agent/types"
)

// ExecuteWorkerResource keeps filesystem paths on the server and uses the
// project writer gate, document restrictions and the managed file primitive.
func (s *Service) ExecuteWorkerResource(ctx context.Context, source WorkerResourceSource, op types.WorkerResourceOperation, active func() bool) (string, error) {
	if active == nil || !active() {
		return "", types.ErrWorkerBoundaryRevoked
	}
	grant, err := s.ResolveWorkerResource(ctx, source, op)
	if err != nil {
		return "", err
	}
	if op.Action == "request" || op.Action == "status" {
		result, err := json.Marshal(map[string]string{"request_id": grant.RequestID, "state": grant.State})
		return string(result), err
	}
	if grant.State != "allowed" || (op.Action == "write" && grant.Mode != "write") || (op.Action != "read" && op.Action != "write" && op.Action != "check") {
		return "", types.ErrWorkerApprovalDenied
	}
	name := path.Join(grant.Directory, op.Path)
	if types.ValidateWorkerFiles([]string{grant.Directory, op.Path, name}) != nil || !editableDocument(name) {
		return "", ErrRouterReadSensitive
	}
	check := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !active() {
			return types.ErrWorkerBoundaryRevoked
		}
		current, err := s.ResolveWorkerResource(ctx, source, op)
		if err != nil {
			return err
		}
		if current.State != "allowed" || current.RequestID != grant.RequestID || current.RootID != grant.RootID || current.RootPath != grant.RootPath || current.Directory != grant.Directory || current.Mode != grant.Mode {
			return types.ErrWorkerBoundaryRevoked
		}
		file := filepath.Join(grant.RootPath, filepath.FromSlash(name))
		if err := checkDocumentRoot(s, grant.RootPath, file); err != nil {
			return err
		}
		info, err := os.Lstat(file)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0111 != 0 {
			return ErrProjectActionSubmitInvalid
		}
		return nil
	}
	lock, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	release, err := s.AcquireNodeWriter(lock, grant.RootPath, "")
	if err != nil {
		return "", err
	}
	defer release()
	read := func() (string, error) {
		text, err := types.ManagedTextFile(ctx, grant.RootPath, name, nil, check, nil)
		if err != nil {
			return "", err
		}
		if _, sensitive := redactRouterReadContent(text); sensitive || strings.ContainsRune(text, 0) {
			return "", ErrRouterReadSensitive
		}
		return text, nil
	}
	before, err := read()
	if err != nil {
		return "", err
	}
	version := projectPayloadHash(before)
	if op.Action == "check" {
		if op.Version != version {
			return "", ErrProjectActionSubmitConflict
		}
		return checkTextSnapshot(ctx, op.Check, before, check)
	}
	if op.Action == "read" {
		result, err := json.Marshal(map[string]string{"content": before, "version": version})
		return string(result), err
	}
	if op.Content == nil || op.Version != version {
		return "", ErrProjectActionSubmitConflict
	}
	if _, sensitive := redactRouterReadContent(*op.Content); sensitive || strings.ContainsRune(*op.Content, 0) {
		return "", ErrRouterReadSensitive
	}
	_, err = types.ManagedTextFile(ctx, grant.RootPath, name, op.Content, check, func(publish func() error) error {
		current, err := read()
		if err != nil {
			return err
		}
		if current != before {
			return ErrProjectActionSubmitConflict
		}
		if err := check(); err != nil {
			return err
		}
		return s.PublishWorkerResource(ctx, source, op, func() error { return types.PublishWorkerResource(ctx, publish) })
	})
	if err != nil {
		return "", err
	}
	after, err := read()
	if err != nil || after != *op.Content {
		return "", errors.Join(ErrProjectActionSubmitUnknown, err)
	}
	result, err := json.Marshal(map[string]string{"state": "verified", "version": projectPayloadHash(after)})
	return string(result), err
}
