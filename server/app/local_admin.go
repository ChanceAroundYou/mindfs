package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"

	"mindfs/internal/profile"
	"mindfs/server/internal/api"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/update"
)

// localAdmin 实现 api.LocalAdmin：所有动作都发生在本进程/本机，不读写节点表，
// 也不经控制面同步。它是 /local/api/... 的唯一后端。
type localAdmin struct {
	store    *profile.Store
	profile  profile.Selection
	stateDir string
	version  string
	addr     string
	role     nodeinfo.Role
	opts     StartOptions
	busy     func() bool
	update   *update.Service
	// transferMu 串行化本进程的接管：两个并发 accept 都写同一份 manifest 会互相覆盖。
	transferMu sync.Mutex
	// restartSelf 单独留出注入点：AcceptTransfer 的测试不能真的重启测试进程。
	restartSelf func() (string, error)
	// controllerURL 只对边缘有意义：配对后指向主控。
	controllerURL string
}

func newLocalAdmin(configDir, addr string, opts StartOptions, stateDir string, updateSvc *update.Service, busy func() bool) *localAdmin {
	sel := opts.Profile
	store := profile.NewStore(configDir)
	if strings.TrimSpace(sel.Name) == "" && strings.TrimSpace(sel.ConfigPath) == "" {
		if resolved, err := store.Resolve(""); err == nil {
			sel = resolved
		}
	}
	if strings.TrimSpace(sel.StateDir) == "" {
		sel.StateDir = stateDir
	}
	if strings.TrimSpace(sel.TokenDir) == "" {
		sel.TokenDir = configDir
	}
	controllerURL := ""
	if opts.ControlSync != nil {
		controllerURL = strings.TrimSpace(opts.ControlSync.PrimaryURL)
	}
	// Workers have no ControlSync block; their relay primary URL is the
	// controller they can reach, so surface it as the controller URL.
	if controllerURL == "" && opts.Relay != nil {
		controllerURL = strings.TrimSpace(opts.Relay.PrimaryURL)
	}
	var restartSelf func() (string, error)
	if updateSvc != nil {
		restartSelf = updateSvc.RestartSelf
	}
	return &localAdmin{
		store:         store,
		profile:       sel,
		stateDir:      stateDir,
		version:       opts.Version,
		addr:          addr,
		role:          effectiveNodeRole(opts),
		opts:          opts,
		busy:          busy,
		update:        updateSvc,
		restartSelf:   restartSelf,
		controllerURL: controllerURL,
	}
}

// Status 的 addr 是启动参数里的监听地址；真实监听地址由 workspace setter
// 单独注入 handler，用于 Host 校验。

func (a *localAdmin) Status(context.Context) (api.LocalStatus, error) {
	state, err := a.store.LoadState()
	if err != nil {
		return api.LocalStatus{}, err
	}
	role := string(a.role)
	legacyRole := ""
	if a.role == nodeinfo.RoleController {
		legacyRole = string(nodeinfo.RoleControl)
	}
	strategy, requiresManual := "unknown", false
	if a.update != nil {
		strategy, requiresManual = a.update.RestartPlan()
	}
	busy := a.busy != nil && a.busy()
	return api.LocalStatus{
		Profile: api.LocalProfileStatus{
			Name:       a.profile.Name,
			Source:     a.profile.Source,
			Explicit:   a.profile.Explicit,
			ConfigPath: a.profile.ConfigPath,
			StateDir:   a.profile.StateDir,
			TokenDir:   a.profile.TokenDir,
		},
		State:         state,
		Role:          role,
		LegacyRole:    legacyRole,
		Version:       a.version,
		Addr:          a.addr,
		Busy:          busy,
		Restart:       api.LocalRestartInfo{Strategy: strategy, RequiresManual: requiresManual},
		ControllerURL: a.controllerURL,
	}, nil
}

func (a *localAdmin) ListProfiles(context.Context) ([]profile.Profile, error) {
	return a.store.List()
}

func (a *localAdmin) ValidateProfile(_ context.Context, name string) error {
	name = strings.TrimSpace(name)
	if err := profile.ValidateName(name); err != nil {
		return fmt.Errorf("%w: %v", api.ErrLocalProfileInvalid, err)
	}
	if err := a.store.Validate(name); err != nil {
		return fmt.Errorf("%w: %v", api.ErrLocalProfileInvalid, err)
	}
	return nil
}

func (a *localAdmin) ActivateProfile(_ context.Context, name string, force, restart bool) (api.LocalActivateResult, error) {
	result := api.LocalActivateResult{Name: name, RestartRequested: restart}
	if a.profile.Explicit {
		return result, fmt.Errorf("%w: current instance started with -config", api.ErrLocalProfileExplicit)
	}
	name = strings.TrimSpace(name)
	if err := profile.ValidateName(name); err != nil {
		return result, fmt.Errorf("%w: %v", api.ErrLocalProfileInvalid, err)
	}
	status, err := a.store.Status(name)
	if err != nil {
		return result, fmt.Errorf("%w: %v", api.ErrLocalProfileInvalid, err)
	}
	if _, err := os.Stat(status.Profile.ConfigPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return result, fmt.Errorf("%w: %s", api.ErrLocalProfileNotFound, name)
		}
		return result, fmt.Errorf("stat profile config: %w", err)
	}
	if !status.Profile.Valid {
		return result, fmt.Errorf("%w: %s", api.ErrLocalProfileInvalid, strings.Join(status.Profile.Warnings, "; "))
	}
	if !force && a.busy != nil && a.busy() {
		return result, fmt.Errorf("%w: 当前有正在进行的回合，使用 force 可强制切换", api.ErrLocalBusy)
	}
	if err := a.store.Activate(name); err != nil {
		return result, fmt.Errorf("%w: %v", api.ErrLocalProfileInvalid, err)
	}
	result.Name = name
	if !restart {
		return result, nil
	}
	if a.update == nil {
		return result, errors.New("restart service unavailable")
	}
	strategy, err := a.update.RestartSelf()
	result.RestartStrategy = strategy
	if errors.Is(err, update.ErrManualRestartRequired) {
		result.RequiresManual = true
		return result, fmt.Errorf("%w: %v", api.ErrLocalManualRestart, err)
	}
	if err != nil {
		return result, fmt.Errorf("restart: %w", err)
	}
	result.Restarting = true
	return result, nil
}

func (a *localAdmin) Restart(_ context.Context, reason string) (api.LocalRestartResult, error) {
	if a.update == nil {
		return api.LocalRestartResult{}, errors.New("restart service unavailable")
	}
	log.Printf("[local] restart requested: %s", reason)
	strategy, err := a.update.RestartSelf()
	result := api.LocalRestartResult{RestartStrategy: strategy}
	if errors.Is(err, update.ErrManualRestartRequired) {
		result.RequiresManual = true
		return result, fmt.Errorf("%w: %v", api.ErrLocalManualRestart, err)
	}
	if err != nil {
		return result, fmt.Errorf("restart: %w", err)
	}
	result.Restarting = true
	return result, nil
}
