package app

import (
	"errors"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"runtime"

	"mindfs/internal/sessionipc"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
)

func newSessionListener(registry *agentgw.CallerRegistry) net.Listener {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		return nil
	}
	listener, err := sessionipc.Listen()
	if err != nil {
		log.Printf("[agentgw] kernel session channel unavailable, using legacy SDK authentication: %v", err)
		return nil
	}
	registry.Channels = agentgw.NewSessionChannels(listener.Addr().String())
	return listener
}

func terminalChannel(registry *agentgw.CallerRegistry, uid, node string) string {
	if registry.Channels == nil || !sessionipc.CanMapLogin() || uid == "" {
		return ""
	}
	registry.Channels.LocalUser = agentgw.CallerIdentity{Role: agentgw.RoleLocalCLI, UserID: uid, NodeName: node}
	return registry.Channels.Address()
}

func serveSessionListener(listener net.Listener, registry *agentgw.CallerRegistry, router http.Handler) func() {
	if listener == nil {
		return func() {}
	}
	path, err := localCLITokenStorePath()
	if err == nil {
		registry.Channels.Receipts, err = agentgw.OpenReceipts(filepath.Join(filepath.Dir(path), "cli-receipts.db"))
	}
	if err != nil {
		log.Printf("[agentgw] CLI writes unavailable: receipt store error: %v", err)
	}
	server := api.NewSessionChannelServer(registry.Channels, router)
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[agentgw] session channel stopped: %v", err)
		}
	}()
	return func() {
		server.Close()
		if s := registry.Channels.Receipts; s != nil {
			s.Close()
		}
	}
}
