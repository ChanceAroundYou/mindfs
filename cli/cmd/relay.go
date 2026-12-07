package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mindfs/internal/profile"
	"mindfs/server/app"
)

// enrollment 段：worker 只拨 relay，不装配控制面；edge 可以把 control_sync
// 作为子能力挂在这里（等价于根级 control_sync，但不能在两处同时配置）。
type startupEnrollmentConfig struct {
	ControllerURL *string                   `json:"controller_url"`
	InstanceID    *string                   `json:"instance_id"`
	Role          *string                   `json:"role"`
	Relay         *startupEnrollmentRelay   `json:"relay"`
	ControlSync   *startupControlSyncConfig `json:"control_sync"`
}

type startupEnrollmentRelay struct {
	Enabled   *bool   `json:"enabled"`
	Name      *string `json:"name"`
	TokenFile *string `json:"token_file"`
	CAFile    *string `json:"ca_file"`
}

// effectiveStartupConfig 把 enrollment.control_sync 视为根级 control_sync 的另一种写法，
// 这样已有的 controlSyncOptions / profile 校验都能复用；两处同时配置时根级优先。
func effectiveStartupConfig(cfg startupConfig) startupConfig {
	if cfg.ControlSync == nil && cfg.Enrollment != nil && cfg.Enrollment.ControlSync != nil {
		cp := cfg
		cp.ControlSync = cfg.Enrollment.ControlSync
		return cp
	}
	return cfg
}

// relayOptions 把 enrollment（或旧 edge 的 control_sync）收敛成独立的拨出配置。
//
// 兼容档：没有 enrollment 时，旧 edge 的 primary_url/token_file/instance_id/
// relay_name/ca_file 原样派生，enabled=true，token 与控制面共用 —— 存量 edge 行为不变。
// token 缺失时返回 nil：那台机器还在等配对，不能因为它没有中继凭据就起不来。
func relayOptions(cfg startupConfig, nodeRole string, cs *app.ControlSyncOptions) (*app.RelayOptions, error) {
	role := strings.ToLower(strings.TrimSpace(nodeRole))
	// 对外名字以节点名为准；显式 relay_name 仍是存量配置的兼容分支，
	// 只在它没有填写时才回退到节点名，避免悄悄改写已经在用的 relay 地址。
	nodeName := ""
	if cfg.Node != nil && cfg.Node.Name != nil {
		nodeName = strings.TrimSpace(*cfg.Node.Name)
	}
	relayName := func(explicit string, fallback string) string {
		if name := strings.TrimSpace(explicit); name != "" {
			return name
		}
		if nodeName != "" {
			return nodeName
		}
		return strings.TrimSpace(fallback)
	}
	if cfg.Enrollment == nil || cfg.Enrollment.Relay == nil {
		// A worker that is enrolled but omits the relay block still relays when
		// the profile carries the conventional relay token. Relay is mandatory
		// for workers, so an explicit "enabled: false" is rejected below.
		if role == "worker" && cfg.Enrollment != nil {
			if opts := implicitWorkerRelay(cfg.Enrollment, cfg, nodeName); opts != nil {
				return opts, nil
			}
		}
		if cs == nil || !cs.Enabled || !strings.EqualFold(cs.Role, "edge") ||
			strings.TrimSpace(cs.PrimaryURL) == "" || cs.Token == "" {
			return nil, nil
		}
		return &app.RelayOptions{
			Enabled:    true,
			PrimaryURL: cs.PrimaryURL,
			Token:      cs.Token,
			InstanceID: cs.InstanceID,
			Name:       relayName(cs.RelayName, cs.InstanceID),
			CAFile:     cs.CAFile,
			Role:       "edge",
		}, nil
	}

	en := cfg.Enrollment
	r := en.Relay
	enabled := true
	if r.Enabled != nil {
		enabled = *r.Enabled
	}
	if !enabled {
		if role == "worker" {
			return nil, errors.New("worker requires relay enabled (direct URL is optional)")
		}
		return nil, nil
	}
	if role != "worker" && role != "edge" {
		return nil, errors.New("enrollment.relay 只适用于 role=worker 或 role=edge")
	}
	primaryURL := strings.TrimSpace(stringValue(en.ControllerURL))
	instanceID := strings.TrimSpace(stringValue(en.InstanceID))
	if instanceID == "" && cfg.Node != nil {
		instanceID = strings.TrimSpace(stringValue(cfg.Node.ID))
	}
	if instanceID == "" {
		instanceID, _ = os.Hostname()
	}
	tokenFile := strings.TrimSpace(stringValue(r.TokenFile))
	if primaryURL == "" || tokenFile == "" {
		return nil, errors.New("enrollment.relay 需要 controller_url 与 token_file")
	}
	token, err := readSyncToken(tokenFile)
	if err != nil {
		return nil, fmt.Errorf("enrollment.relay: %w", err)
	}
	return &app.RelayOptions{
		Enabled:    true,
		PrimaryURL: primaryURL,
		Token:      token,
		InstanceID: instanceID,
		Name:       relayName(stringValue(r.Name), instanceID),
		CAFile:     strings.TrimSpace(stringValue(r.CAFile)),
		Role:       role,
	}, nil
}

// implicitWorkerRelay enables relay for an enrolled worker that has no explicit
// enrollment.relay block, provided the profile already carries the conventional
// <token_dir>/relay.token. It returns nil when that token is absent so legacy
// configs keep booting.
func implicitWorkerRelay(en *startupEnrollmentConfig, cfg startupConfig, nodeName string) *app.RelayOptions {
	primaryURL := strings.TrimSpace(stringValue(en.ControllerURL))
	if primaryURL == "" {
		return nil
	}
	tokenFile := defaultRelayTokenFile()
	if tokenFile == "" {
		return nil
	}
	token, err := readSyncToken(tokenFile)
	if err != nil {
		return nil
	}
	instanceID := strings.TrimSpace(stringValue(en.InstanceID))
	if instanceID == "" && cfg.Node != nil {
		instanceID = strings.TrimSpace(stringValue(cfg.Node.ID))
	}
	if instanceID == "" {
		instanceID, _ = os.Hostname()
	}
	name := nodeName
	if name == "" {
		name = instanceID
	}
	return &app.RelayOptions{
		Enabled:    true,
		PrimaryURL: primaryURL,
		Token:      token,
		InstanceID: instanceID,
		Name:       name,
		Role:       "worker",
	}
}

// defaultRelayTokenFile resolves <token_dir>/relay.token for the active profile.
func defaultRelayTokenFile() string {
	dir, err := autoStartConfigDir()
	if err != nil {
		return ""
	}
	sel, err := profile.NewStore(dir).Resolve("")
	if err != nil {
		return ""
	}
	tokenDir := strings.TrimSpace(sel.TokenDir)
	if tokenDir == "" {
		return ""
	}
	return filepath.Join(tokenDir, "relay.token")
}
