package app

import (
	"context"
	"mindfs/internal/codexsync"
	"mindfs/server/internal/preferences"
	"time"
)

func startManagedAgentRunner(ctx context.Context, opts StartOptions, localAdmin *localAdmin, sharedPrefs *preferences.Store) {
	if opts.AgentConfigSyncEnabled != nil && !*opts.AgentConfigSyncEnabled {
		codexsync.Disable()
	} else {
		profileInitialized := false
		initializeProfile := func() error {
			if profileInitialized {
				return nil
			}
			if err := initializeCodexProfileSelection(sharedPrefs); err != nil {
				return err
			}
			profileInitialized = true
			return nil
		}
		codexsync.StartRunnerWith(ctx, 5*time.Minute, func(runCtx context.Context) (codexsync.Result, error) {
			paths, err := codexsync.ResolvePaths()
			if err != nil {
				return codexsync.Result{State: "unavailable", Message: "managed paths unavailable"}, err
			}
			if !localAdmin.role.Capabilities().AuthoritativeControlPlane {
				var result codexsync.Result
				err = pullManagedFiles(runCtx, localAdmin, paths, func() error {
					if initErr := initializeProfile(); initErr != nil {
						return initErr
					}
					var runErr error
					if codexsync.ManagedReady(paths) {
						result, runErr = codexsync.RunAt(runCtx, codexsync.ModeSync, paths)
					} else {
						result, runErr = codexsync.RunInitialAt(runCtx, codexsync.ModeSync, paths)
					}
					return runErr
				})
				if err != nil {
					return codexsync.Result{State: "pending", Message: err.Error()}, err
				}
				return result, nil
			}
			if !codexsync.ManagedReady(paths) {
				return codexsync.Result{State: "unavailable", Message: "managed files have not been imported"}, nil
			}
			if err = initializeProfile(); err != nil {
				return codexsync.Result{State: "pending", Message: err.Error()}, err
			}
			return codexsync.RunAt(runCtx, codexsync.ModeSync, paths)
		})
	}
}
