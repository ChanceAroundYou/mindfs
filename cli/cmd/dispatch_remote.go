package main

import (
	"strings"

	"mindfs/server/app"
)

// dispatchRemoteOptions maps config.json `dispatch.remote` into StartOptions.
// An absent or effectively empty section stays nil so the daemon keeps the
// target endpoint closed and behaves exactly like the old binary.
func dispatchRemoteOptions(cfg *startupConfig) *app.DispatchRemoteOptions {
	if cfg == nil || cfg.Dispatch == nil || cfg.Dispatch.Remote == nil {
		return nil
	}
	remote := cfg.Dispatch.Remote
	out := &app.DispatchRemoteOptions{}
	if remote.Enabled != nil {
		out.Enabled = *remote.Enabled
	}
	if remote.NodeTokenFile != nil {
		out.NodeTokenFile = strings.TrimSpace(*remote.NodeTokenFile)
	}
	if !out.Enabled && out.NodeTokenFile == "" {
		return nil
	}
	return out
}
