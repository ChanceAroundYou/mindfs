package codexsync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func RunAt(ctx context.Context, mode Mode, paths Paths) (Result, error) {
	return runAt(ctx, mode, paths, false)
}

// RunInitialAt applies a complete explicitly imported or pulled tree before its ready marker is committed.
func RunInitialAt(ctx context.Context, mode Mode, paths Paths) (Result, error) {
	if mode != ModeApply && mode != ModeSync {
		return Result{State: "invalid"}, errors.New("invalid initial managed mode")
	}
	return runAt(ctx, mode, paths, true)
}

func runAt(ctx context.Context, mode Mode, paths Paths, initial bool) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validatePaths(paths); err != nil {
		return Result{State: "unavailable", Message: "local configuration paths are incomplete"}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	switch mode {
	case ModeCheck:
		result, err := check(paths)
		result.LastAttemptAt = now
		return result, err
	case ModeCheckRuntime:
		if err := CheckRuntimeAt(paths); err != nil {
			return Result{State: "pending", LastAttemptAt: now, Message: "local Codex runtime config differs from the active shared profile"}, err
		}
		return Result{State: "synced", LastAttemptAt: now, Message: "local Codex runtime config matches the active shared profile"}, nil
	case ModeRender, ModeApply, ModeSync:
		if !initial && !ManagedReady(paths) {
			return Result{State: "unavailable", LastAttemptAt: now, Message: "managed files have not been imported or pulled"}, errors.New("managed files not initialized")
		}
		release, err := acquireLock(paths.StateDir)
		if err != nil {
			return Result{State: "pending", LastAttemptAt: now, Message: "another configuration operation is running"}, err
		}
		defer release()
		failureState := "conflict"
		err = WithManagedHome(paths, func() error {
			if mode == ModeApply {
				if e := prepareLocalProfileEdit(paths); e != nil {
					return e
				}
				failureState = "invalid"
				if e := migrate(paths); e != nil {
					return e
				}
				failureState = "conflict"
			}
			failureState = "invalid"
			if e := validateAllSharedSources(paths); e != nil {
				return e
			}
			failureState = "conflict"
			if e := ApplyManagedAdapters(paths); e != nil {
				return e
			}
			failureState = "invalid"
			if mode == ModeRender {
				if e := renderRuntimeRequired(paths); e != nil {
					return e
				}
			} else if e := renderRuntime(paths); e != nil {
				return e
			}
			if e := renderSharedHarnessRuntimes(paths); e != nil {
				return e
			}
			failureState = "conflict"
			return ensureLLMuxProfile(paths)
		})
		if err != nil {
			return Result{State: failureState, LastAttemptAt: now, Message: "local managed configuration could not be applied"}, err
		}

		return Result{State: "synced", LastAttemptAt: now, LastSuccessAt: time.Now().UTC().Format(time.RFC3339), Message: "managed configuration applied locally"}, nil

	default:
		return Result{State: "invalid", LastAttemptAt: now, Message: "mode must be check, apply, sync, render, or check-runtime"}, errors.New("unknown Codex sync mode")
	}
}

func validatePaths(paths Paths) error {
	for _, value := range []string{
		paths.AgentsRoot, paths.CodexHome, paths.MindFSConfig, paths.SharedDefault,
		paths.SharedLLMux, paths.SharedProviders, paths.RuntimeConfig, paths.RuntimeLLMux,
		paths.SnapshotsRoot, paths.DefaultSnapshot, paths.LLMuxSnapshot,
		paths.LegacyProviders, paths.LocalSecrets, paths.StateDir,
		paths.ClaudeHome, paths.SharedClaudeSettings, paths.SharedClaudeMCP,
		paths.ClaudeLocalSettings, paths.ClaudeRuntimeSettings, paths.ClaudeRuntimeMCP, paths.ClaudeJSON,
	} {
		if strings.TrimSpace(value) == "" {
			return errors.New("incomplete Codex sync paths")
		}
	}
	return nil
}

func check(paths Paths) (Result, error) {
	if !ManagedReady(paths) {
		return Result{State: "unavailable", Message: "managed files have not been imported or pulled"}, errors.New("managed files not initialized")
	}
	if _, err := ManagedFiles(paths); err != nil {
		return Result{State: "invalid", Message: "managed files are invalid"}, err
	}
	if err := validateAllSharedSources(paths); err != nil {
		return Result{State: "invalid", Message: "shared configuration failed validation"}, err
	}
	return Result{State: "synced", Message: "managed configuration is valid"}, nil
}

func validateSharedSources(paths Paths) error {
	for _, item := range []struct {
		path string
		kind string
	}{
		{paths.SharedDefault, "default"},
		{paths.SharedLLMux, "llmux"},
	} {
		payload, err := readOptional(item.path)
		if err != nil {
			return fmt.Errorf("read shared %s profile: %w", item.kind, err)
		}
		if payload == nil {
			continue
		}
		if err := ValidateSharedProfile(item.kind, payload); err != nil {
			return fmt.Errorf("shared %s profile: %w", item.kind, err)
		}
	}
	providers, err := readOptional(paths.SharedProviders)
	if err != nil {
		return fmt.Errorf("read shared provider metadata: %w", err)
	}
	if providers != nil {
		if err := ValidateProviderMetadata(providers); err != nil {
			return err
		}
	}
	return nil
}

func readOptional(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	if info.Size() > maxSharedConfigBytes {
		return nil, fmt.Errorf("%s exceeds 1 MiB", filepath.Base(path))
	}
	return os.ReadFile(path)
}

func safeMigrationMessage(err error) string {
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "conflict"):
		return "local snapshot and shared source differ; resolve the reported setting before migration"
	case strings.Contains(message, "credential"), strings.Contains(message, "apikey"), strings.Contains(message, "token"):
		return "migration stopped because shared data contains a forbidden credential field"
	default:
		return "migration validation failed; no runtime configuration was replaced"
	}
}
