package app

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"mindfs/server/internal/config"
)

const _ = 0 // G-ZK 批次 6：rotating local CLI token 已删除，本常量仅占位历史。

type localCLITokenStore struct {
	Channels  map[string]string `json:"channels,omitempty"`
	Tokens    map[string]string `json:"tokens"`
	TLS       map[string]bool   `json:"tls,omitempty"`
	Prefixes  map[string]string `json:"prefixes,omitempty"`
	NodeNames map[string]string `json:"node_names,omitempty"`
}

// LocalCLIEndpoint is the loopback endpoint metadata a managed harness needs to
// reach this daemon: the TCP address, the deployment path prefix, the node name
// it is talking to, the bearer token, and whether TLS is in use.
type LocalCLIEndpoint struct {
	Channel  string
	Addr     string
	Prefix   string
	NodeName string
	Token    string
	TLS      bool
}

func EnsureLocalCLIToken(addr string, useTLS bool) (string, error) {
	return EnsureLocalCLIEndpoint(addr, "", "", useTLS)
}

// EnsureLocalCLIEndpoint records the loopback endpoint metadata for addr
// (deployment prefix, node name, TLS). G-ZK batch 6 removed the rotating
// local CLI token: the endpoint file is discovery metadata only, there is
// no bearer secret to rotate or validate. It returns the (always empty)
// token slot for source compatibility with older callers.
func EnsureLocalCLIEndpoint(addr, prefix, nodeName string, useTLS bool) (string, error) {
	return ensureEndpointChannel(addr, prefix, nodeName, useTLS, "")
}

func ensureEndpointChannel(addr, prefix, nodeName string, useTLS bool, channel string) (string, error) {
	path, err := localCLITokenStorePath()
	if err != nil {
		return "", err
	}
	store, err := readLocalCLITokenStore(path)
	if err != nil {
		return "", err
	}
	key := localCLITokenKey(addr)
	delete(store.Tokens, key)
	delete(store.Channels, key)
	if channel != "" {
		if store.Channels == nil {
			store.Channels = make(map[string]string)
		}
		store.Channels[key] = channel
	}
	if store.TLS == nil {
		store.TLS = make(map[string]bool)
	}
	store.TLS[key] = useTLS
	if prefix = strings.TrimSpace(prefix); prefix != "" {
		if store.Prefixes == nil {
			store.Prefixes = make(map[string]string)
		}
		store.Prefixes[key] = prefix
	}
	if nodeName = strings.TrimSpace(nodeName); nodeName != "" {
		if store.NodeNames == nil {
			store.NodeNames = make(map[string]string)
		}
		store.NodeNames[key] = nodeName
	}
	if err := writeLocalCLITokenStore(path, store); err != nil {
		return "", err
	}
	return "", nil
}

// ReadLocalCLITLS returns the running service's transport. Older token stores
// have no transport metadata and retain the HTTP default.
func ReadLocalCLITLS(addr string) (bool, error) {
	path, err := localCLITokenStorePath()
	if err != nil {
		return false, err
	}
	store, err := readLocalCLITokenStore(path)
	if err != nil {
		return false, err
	}
	return store.TLS[localCLITokenKey(addr)], nil
}

// ReadLocalCLIToken is retained for source compatibility; the rotating
// token no longer exists (G-ZK batch 6), so it always returns empty.
// New callers must not require a token from the endpoint file.
func ReadLocalCLIToken(addr string) (string, error) {
	if _, err := ReadLocalCLIEndpoint(addr); err != nil {
		return "", err
	}
	return "", nil
}

// ReadLocalCLIEndpoint returns the loopback endpoint metadata recorded for addr.
// Prefix and NodeName are empty for token stores written before this metadata
// existed; callers fall back to their own defaults in that case.
func ReadLocalCLIEndpoint(addr string) (LocalCLIEndpoint, error) {
	path, err := localCLITokenStorePath()
	if err != nil {
		return LocalCLIEndpoint{}, err
	}
	store, err := readLocalCLITokenStore(path)
	if err != nil {
		return LocalCLIEndpoint{}, err
	}
	key := localCLITokenKey(addr)
	// A single recorded endpoint is unambiguous, even on a non-default port.
	// Keep the conventional default when it is recorded or multiple entries exist.
	if strings.TrimSpace(addr) == "" {
		if _, hasDefault := store.TLS[key]; !hasDefault && len(store.TLS) == 1 {
			for candidate := range store.TLS {
				key = candidate
			}
		}
	}
	_, known := store.TLS[key]
	if !known {
		if _, tok := store.Tokens[key]; !tok {
			if len(store.Prefixes) == 0 && len(store.NodeNames) == 0 {
				return LocalCLIEndpoint{}, fmt.Errorf("local CLI endpoint not found for %s", addr)
			}
		}
	}
	return LocalCLIEndpoint{
		Addr: key, Channel: store.Channels[key],
		Prefix:   store.Prefixes[key],
		NodeName: store.NodeNames[key],
		Token:    "",
		TLS:      store.TLS[key],
	}, nil
}

func readLocalCLITokenStore(path string) (localCLITokenStore, error) {
	store := localCLITokenStore{Tokens: make(map[string]string)}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return store, nil
		}
		return localCLITokenStore{}, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return store, nil
	}
	if err := json.Unmarshal(raw, &store); err != nil {
		return localCLITokenStore{}, err
	}
	if store.Tokens == nil {
		store.Tokens = make(map[string]string)
	}
	return store, nil
}

func writeLocalCLITokenStore(path string, store localCLITokenStore) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func localCLITokenStorePath() (string, error) {
	dir, err := config.MindFSConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "local-cli-tokens.json"), nil
}

func localCLITokenKey(addr string) string {
	addr = strings.TrimSpace(addr)
	if u, err := url.Parse(addr); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		addr = net.JoinHostPort(u.Hostname(), u.Port())
	}
	if addr == "" {
		return "127.0.0.1:7331"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host = "127.0.0.1"
		port = strings.TrimPrefix(addr, ":")
	}
	if strings.TrimSpace(host) == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	if strings.TrimSpace(port) == "" {
		port = "7331"
	}
	return net.JoinHostPort(host, port)
}
