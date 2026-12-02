package app

// 主控经 relay 控制通道下发的远程角色切换。
//
// 目标节点只做两件事：按目标角色找一个本机有效配置档，然后走与「设备身份」
// 页面相同的激活流程（写 active-profile + 重启）。切换 controller 不在这里做：
// 主控交接有 generation / 账户绑定 / 快照一整套状态机，必须走既有接管流程。

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
)

// remoteRoleCommand 执行一条 switch-role 指令。
func remoteRoleCommand(admin api.LocalAdmin, cmd controlsync.Command) controlsync.CommandResult {
	result := controlsync.CommandResult{ID: cmd.ID}
	if cmd.Kind != controlsync.CommandSwitchRole {
		result.Error = fmt.Sprintf("unsupported command %q", cmd.Kind)
		return result
	}
	if admin == nil {
		result.Error = "local administration is unavailable on this node"
		return result
	}
	role := nodeinfo.Normalize(cmd.Role)
	switch nodeinfo.Role(role) {
	case nodeinfo.RoleWorker, nodeinfo.RoleEdge:
	case nodeinfo.RoleController:
		result.Error = "switching to controller requires the takeover flow"
		return result
	default:
		result.Error = fmt.Sprintf("unsupported role %q", cmd.Role)
		return result
	}

	ctx := context.Background()
	profiles, err := admin.ListProfiles(ctx)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	picked := ""
	activeSame := false
	for _, p := range profiles {
		if !p.Valid || strings.TrimSpace(p.Role) != string(role) || strings.TrimSpace(p.Name) == "" {
			continue
		}
		if p.Active {
			activeSame = true
		}
		if picked == "" {
			picked = p.Name
		}
	}
	if activeSame {
		result.OK = true
		result.Message = "already running role " + string(role)
		return result
	}
	if picked == "" {
		result.Error = "no valid profile configured for role " + string(role)
		return result
	}

	out, err := admin.ActivateProfile(ctx, picked, cmd.Force, true)
	switch {
	case err == nil:
		result.OK = true
		result.Restarting = out.RestartRequested
		result.Message = "switched to profile " + out.Name
	case errors.Is(err, api.ErrLocalManualRestart):
		// 配置档已经切过去了，只是这台机器的 system 单元需要人工重启。
		result.OK = true
		result.Manual = true
		result.Message = "profile switched; manual restart required"
	case errors.Is(err, api.ErrLocalBusy):
		result.Error = "node is busy; retry with force to interrupt running turns"
	case errors.Is(err, api.ErrLocalProfileExplicit):
		result.Error = "node was started with an explicit -config; remote switching is disabled"
	case errors.Is(err, api.ErrLocalProfileNotFound), errors.Is(err, api.ErrLocalProfileInvalid):
		result.Error = err.Error()
	default:
		result.Error = err.Error()
	}
	return result
}
