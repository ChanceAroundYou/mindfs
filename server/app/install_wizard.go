package app

import (
	"context"

	"mindfs/server/internal/controlsync"
)

// 安装向导用到的控制面动作，转发到内部 controlsync 包。
//
// cli/cmd 不能 import server/internal/*，但安装器必须复用与运行时完全一致的探活 /
// 验 token / 查重 / 落盘逻辑 —— 各写一份就会「验证时说可用、配对时又失败」。
// 这里只做薄转发，判断与落盘都在 controlsync 里。

// VerifyPrimaryForInstall 验证主控可达、角色是 controller、token 被接受。不落盘。
func VerifyPrimaryForInstall(ctx context.Context, primaryURL, token, caFile string) error {
	return controlsync.ProbePrimary(ctx, primaryURL, token, caFile)
}

// VerifyNodeNameForInstall 向主控查询节点名是否可用。主控不可达时如实返回错误。
func VerifyNodeNameForInstall(ctx context.Context, primaryURL, name, caFile string) (bool, string, error) {
	return controlsync.ProbeNodeName(ctx, primaryURL, name, caFile)
}

// PairEdgeForInstall 完成一次安装期配对：探活 → 验 token → 查重 → 落 token → 写 config。
//
// 与 Web 配对页走同一条 controlsync.Pair 路径（含失败回滚），安装页只是把向导里
// 收集到的值传进来。tokenFile 必须落在本机 profile 的运行时目录，否则写进去的
// token 没有任何进程会读。
func PairEdgeForInstall(ctx context.Context, primaryURL, token, nodeName, instanceID, caFile, tokenFile, configPath string) error {
	_, err := controlsync.Pair(ctx, controlsync.PairRequest{
		PrimaryURL: primaryURL,
		Token:      token,
		InstanceID: instanceID,
		CAFile:     caFile,
		NodeName:   nodeName,
	}, tokenFile, configPath)
	return err
}
