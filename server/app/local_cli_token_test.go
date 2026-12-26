package app

import (
	"encoding/json"
	"os"
	"testing"

	"mindfs/server/internal/testutil"
)

// G-ZK batch 6：rotating local CLI token 已删除；端点文件只保留发现元数据
// （addr/prefix/node/tls），Token 恒空，旧 tokens 条目在 Ensure 时清除。

func TestLocalCLIEndpointKeepsTLSByAddress(t *testing.T) {
	setTestConfigHome(t, t.TempDir())

	if _, err := EnsureLocalCLIToken("127.0.0.1:7331", true); err != nil {
		t.Fatalf("EnsureLocalCLIToken first: %v", err)
	}
	if _, err := EnsureLocalCLIToken("127.0.0.1:9000", false); err != nil {
		t.Fatalf("EnsureLocalCLIToken second: %v", err)
	}
	for addr, want := range map[string]bool{":7331": true, "127.0.0.1:9000": false} {
		if got, err := ReadLocalCLITLS(addr); err != nil || got != want {
			t.Fatalf("TLS for %s = %v, %v; want %v", addr, got, err, want)
		}
	}
	if _, err := EnsureLocalCLIToken(":7331", false); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadLocalCLITLS(":7331"); err != nil || got {
		t.Fatalf("TLS after HTTP restart = %v, %v", got, err)
	}
	if tok, err := ReadLocalCLIToken(":7331"); err != nil || tok != "" {
		t.Fatalf("ReadLocalCLIToken = %q, %v; want empty (token removed)", tok, err)
	}
}

func TestLocalCLIEndpointStoresPrefixAndNodeName(t *testing.T) {
	setTestConfigHome(t, t.TempDir())

	if tok, err := EnsureLocalCLIEndpoint("127.0.0.1:7331", "/mindfs", "home", false); err != nil || tok != "" {
		t.Fatalf("EnsureLocalCLIEndpoint = %q, %v; want empty token slot", tok, err)
	}

	ep, err := ReadLocalCLIEndpoint(":7331")
	if err != nil {
		t.Fatalf("ReadLocalCLIEndpoint: %v", err)
	}
	if ep.Addr != "127.0.0.1:7331" || ep.Prefix != "/mindfs" || ep.NodeName != "home" || ep.Token != "" || ep.TLS {
		t.Fatalf("endpoint = %+v", ep)
	}
}

func TestLocalCLITLSLegacyStore(t *testing.T) {
	setTestConfigHome(t, t.TempDir())
	path, err := localCLITokenStorePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeLocalCLITokenStore(path, localCLITokenStore{Tokens: map[string]string{"127.0.0.1:7331": "legacy"}}); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadLocalCLITLS(":7331"); err != nil || got {
		t.Fatalf("legacy TLS = %v, %v", got, err)
	}
	if token, err := ReadLocalCLIToken(":7331"); err != nil || token != "" {
		t.Fatalf("legacy token = %q, %v; want empty (removed)", token, err)
	}
	// Ensure clears stale token material from legacy stores.
	if _, err := EnsureLocalCLIToken(":7331", false); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var store localCLITokenStore
	if err := json.Unmarshal(raw, &store); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Tokens["127.0.0.1:7331"]; ok {
		t.Fatal("legacy token entry must be cleared on ensure")
	}
}

func TestLocalCLIEndpointStoreWritesSinglePrivateFile(t *testing.T) {
	configRoot := t.TempDir()
	setTestConfigHome(t, configRoot)

	if _, err := EnsureLocalCLIToken(":7331", false); err != nil {
		t.Fatalf("EnsureLocalCLIToken: %v", err)
	}
	path, err := localCLITokenStorePath()
	if err != nil {
		t.Fatalf("localCLITokenStorePath: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat token store: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("token store mode = %o, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token store: %v", err)
	}
	var store localCLITokenStore
	if err := json.Unmarshal(raw, &store); err != nil {
		t.Fatalf("unmarshal token store: %v", err)
	}
	if len(store.Tokens) != 0 {
		t.Fatalf("token count = %d, want 0 (removed)", len(store.Tokens))
	}
}

func setTestConfigHome(t *testing.T, dir string) {
	t.Helper()
	testutil.IsolateUserDirs(t, dir)
}

func TestLocalChannelDiscoveryIsEndpointScoped(t *testing.T) {
	setTestConfigHome(t, t.TempDir())
	addr := "127.0.0.1:8765"
	if _, err := ensureEndpointChannel(addr, "", "home", false, "socket"); err != nil {
		t.Fatal(err)
	}
	ep, err := ReadLocalCLIEndpoint(addr)
	if err != nil || ep.Channel != "socket" {
		t.Fatal("lost IPC address")
	}
	if alt, _ := ReadLocalCLIEndpoint("127.0.0.1:7123"); alt.Channel != "" {
		t.Fatal("cross-endpoint binding")
	}
	if _, err := EnsureLocalCLIEndpoint(addr, "", "home", false); err != nil {
		t.Fatal(err)
	}
	if ep, _ = ReadLocalCLIEndpoint(addr); ep.Channel != "" {
		t.Fatal("stale IPC address")
	}
}

func TestLocalCLIEndpointDiscoversSingleNondefaultPort(t *testing.T) {
	setTestConfigHome(t, t.TempDir())
	if _, err := EnsureLocalCLIEndpoint("127.0.0.1:7341", "/mindfs", "hasee-wsl", false); err != nil {
		t.Fatal(err)
	}
	ep, err := ReadLocalCLIEndpoint("")
	if err != nil || ep.Addr != "127.0.0.1:7341" || ep.Prefix != "/mindfs" {
		t.Fatalf("endpoint = %+v err=%v", ep, err)
	}
	if _, err = EnsureLocalCLIEndpoint("127.0.0.1:7331", "/mindfs", "home", false); err != nil {
		t.Fatal(err)
	}
	ep, err = ReadLocalCLIEndpoint("")
	if err != nil || ep.Addr != "127.0.0.1:7331" {
		t.Fatalf("default endpoint = %+v err=%v", ep, err)
	}
}
