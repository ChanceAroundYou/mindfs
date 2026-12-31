package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"mindfs/internal/codexsync"
)

func runAgentConfigSyncCommand(args []string) (bool, error) {
	return runAgentConfigSyncCommandWith(args, os.Stdout, func(ctx context.Context, mode codexsync.Mode) (codexsync.Result, error) {
		cfg, _, err := loadStartupConfigReadOnly("")
		if err != nil {
			return codexsync.Result{State: "unavailable", Message: "could not read configuration"}, err
		}
		enabled := agentConfigSyncEnabled(cfg)
		if enabled != nil && !*enabled {
			return codexsync.Result{State: "disabled", Message: "shared configuration sync is disabled by configuration"}, errors.New("shared configuration sync is disabled")
		}
		if agentConfigDeviceRole(cfg) && (mode == codexsync.ModeApply || mode == codexsync.ModeSync || mode == codexsync.ModeRender) {
			return codexsync.Result{State: "unavailable", Message: "device synchronization runs through the paired node runner"}, errors.New("use the paired node runner")
		}
		paths, err := codexsync.ResolvePaths()
		if err != nil {
			return codexsync.Result{State: "unavailable", Message: "managed paths unavailable"}, err
		}
		if mode == codexsync.ModeApply && !codexsync.ManagedReady(paths) {
			home, e := os.UserHomeDir()
			if e != nil {
				return codexsync.Result{State: "unavailable", Message: "home unavailable"}, e
			}
			if e = codexsync.ImportManagedFiles(paths, filepath.Join(home, ".agents")); e != nil {
				return codexsync.Result{State: "conflict", Message: "managed import failed"}, e
			}
			result, err := codexsync.RunInitialAt(ctx, mode, paths)
			if err != nil {
				return result, err
			}
			if err := codexsync.MarkManagedReady(paths); err != nil {
				return codexsync.Result{State: "pending", Message: "managed files applied but readiness could not be recorded"}, err
			}
			return result, nil
		}
		return codexsync.RunAt(ctx, mode, paths)
	})
}

func runAgentConfigSyncCommandWith(
	args []string,
	stdout io.Writer,
	run func(context.Context, codexsync.Mode) (codexsync.Result, error),
) (bool, error) {
	if len(args) == 0 || args[0] != "agents-config-sync" {
		return false, nil
	}
	flags := flag.NewFlagSet("agents-config-sync", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	check := flags.Bool("check", false, "inspect local sync state without changing files")
	apply := flags.Bool("apply", false, "migrate local snapshots into shared sources and render local config")
	sync := flags.Bool("sync", false, "apply managed configuration locally")
	render := flags.Bool("render", false, "render the active local Codex profile without Git transport")
	sessionContext := flags.Bool("session-context", false, "print managed SessionStart context")
	checkRuntime := flags.Bool("check-runtime", false, "check active Codex runtime rendering without changing files")
	if err := flags.Parse(args[1:]); err != nil {
		return true, errors.New("usage: mindfs agents-config-sync --check|--apply|--sync|--render|--check-runtime|--session-context")
	}
	if flags.NArg() != 0 || boolCount(*check, *apply, *sync, *render, *checkRuntime, *sessionContext) != 1 {
		return true, errors.New("usage: mindfs agents-config-sync --check|--apply|--sync|--render|--check-runtime|--session-context")
	}
	if *sessionContext {
		cfg, _, err := loadStartupConfigReadOnly("")
		if err != nil {
			return true, err
		}
		enabled := agentConfigSyncEnabled(cfg)
		if enabled != nil && !*enabled {
			return true, errors.New("shared configuration sync is disabled")
		}
		p, err := codexsync.ResolvePaths()
		if err != nil {
			return true, err
		}
		if !codexsync.ManagedReady(p) {
			return true, errors.New("managed files not initialized")
		}
		data, err := codexsync.ManagedSessionContext(p)
		if err != nil {
			return true, err
		}
		_, err = fmt.Fprintln(stdout, string(data))
		return true, err
	}
	mode := codexsync.ModeSync
	switch {
	case *check:
		mode = codexsync.ModeCheck
	case *apply:
		mode = codexsync.ModeApply
	case *render:
		mode = codexsync.ModeRender
	case *checkRuntime:
		mode = codexsync.ModeCheckRuntime
	}
	result, err := run(context.Background(), mode)
	encoded, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		return true, errors.New("could not encode sync status")
	}
	if _, writeErr := fmt.Fprintln(stdout, string(encoded)); writeErr != nil {
		return true, errors.New("could not write sync status")
	}
	return true, err
}

func boolCount(values ...bool) int {
	count := 0
	for _, value := range values {
		if value {
			count++
		}
	}
	return count
}

func agentConfigDeviceRole(cfg startupConfig) bool {
	cfg = effectiveStartupConfig(cfg)
	if cfg.Role != nil {
		role := strings.TrimSpace(*cfg.Role)
		if strings.EqualFold(role, "worker") || strings.EqualFold(role, "edge") {
			return true
		}
	}
	return cfg.ControlSync != nil && cfg.ControlSync.Role != nil && strings.EqualFold(strings.TrimSpace(*cfg.ControlSync.Role), "edge")
}
