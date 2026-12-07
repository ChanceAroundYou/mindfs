package app

import (
	"log"
	"strings"

	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
)

// workflowRelayClientFor 只在 role=worker 且 relay 拨出配置完整时构造。
// controller/edge 不建客户端：它们的 /api/workflows 直接读写本地控制面库。
func workflowRelayClientFor(opts StartOptions) api.WorkflowRelayClient {
	if !effectiveNodeRole(opts).IsWorker() {
		return nil
	}
	if opts.Relay == nil || !opts.Relay.Enabled {
		return nil
	}
	if strings.TrimSpace(opts.Relay.PrimaryURL) == "" ||
		strings.TrimSpace(opts.Relay.Token) == "" ||
		strings.TrimSpace(opts.Relay.InstanceID) == "" {
		return nil
	}
	client, err := controlsync.NewWorkflowRelayClient(controlsync.WorkflowRelayOptions{
		PrimaryURL: opts.Relay.PrimaryURL,
		Token:      opts.Relay.Token,
		InstanceID: opts.Relay.InstanceID,
		CAFile:     opts.Relay.CAFile,
	})
	if err != nil {
		log.Printf("[workflows] relay client disabled: %v", err)
		return nil
	}
	return client
}
