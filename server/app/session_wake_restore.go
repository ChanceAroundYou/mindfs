package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// Worker account directories use the stable derived ID, not a username. The
// worker has no authoritative remote account table; a matching persisted wake
// is the local evidence of an earlier authorized reservation.
func derivedWakeAccountID(id string) bool {
	if len(id) != 18 || !strings.HasPrefix(id, "u_") {
		return false
	}
	for _, c := range id[2:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (m *workspaceManager) restoreSessionWakeWorkspaces(ctx context.Context, start func(string) error) error {
	if m.shared.auth == nil || strings.TrimSpace(m.baseDir) == "" {
		return nil
	}
	dirs, err := os.ReadDir(m.baseDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	primary := m.PrimaryUserID()
	worker := m.Role().IsWorker()
	var failures []error
	for _, dir := range dirs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		id := dir.Name()
		if !dir.IsDir() || !validAccountID(id) || id == primary {
			continue
		}
		user, userErr := m.shared.auth.Get(id)
		if userErr == nil && user.Disabled {
			continue
		}
		if userErr != nil && (!worker || !derivedWakeAccountID(id)) {
			continue
		}
		accountDir := filepath.Join(m.baseDir, id)
		registry := fs.NewRegistryAt(filepath.Join(accountDir, "registry.json"), filepath.Join(accountDir, "meta"))
		if err := registry.Load(); err != nil {
			failures = append(failures, fmt.Errorf("account %s registry: %w", id, err))
			continue
		}
		for _, root := range registry.List() {
			active, err := session.HasActiveSessionWakeOnDisk(ctx, root, id)
			if err != nil {
				failures = append(failures, fmt.Errorf("account %s root %s: %w", id, root.ID, err))
				continue
			}
			if !active {
				continue
			}
			// A controller account may have been disabled while its database was read.
			if !worker {
				user, err = m.shared.auth.Get(id)
				if err != nil || user.Disabled {
					break
				}
			}
			if err := start(id); err != nil {
				failures = append(failures, fmt.Errorf("account %s: %w", id, err))
			}
			break
		}
	}
	return errors.Join(failures...)
}

func (m *workspaceManager) startSessionWakeRecovery(ctx context.Context) {
	go func() {
		for ctx.Err() == nil {
			err := m.restoreSessionWakeWorkspaces(ctx, func(id string) error { _, err := m.workspaceByID(id); return err })
			if err == nil || ctx.Err() != nil {
				return
			}
			log.Printf("[session-wake] account recovery: %v", err)
			timer := time.NewTimer(10 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}
