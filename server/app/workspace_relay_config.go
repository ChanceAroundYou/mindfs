package app

import "strings"

// feishuRelayConfig 是从 StartOptions 收敛出的进程级飞书中继身份。
// Token/URL/NodeID 都是配置值；trim 在这里做一次，后面各处只比较与透传。
type feishuRelayConfig struct {
	Token  string
	URL    string
	NodeID string
}

func feishuRelayConfigFromOptions(opts StartOptions) feishuRelayConfig {
	return feishuRelayConfig{
		Token:  strings.TrimSpace(opts.Feishu.RelayToken),
		URL:    strings.TrimSpace(opts.FeishuRelayURL),
		NodeID: strings.TrimSpace(opts.FeishuNodeID),
	}
}

// relayInstanceID 让 worker 在只配了 relay、没有 control_sync 身份时也能在
// /health 里自报实例名；前端据此判断这台设备是否可被远程管理。
func relayInstanceID(opts *RelayOptions) string {
	if opts == nil {
		return ""
	}
	return strings.TrimSpace(opts.InstanceID)
}
