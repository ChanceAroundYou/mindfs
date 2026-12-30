package proxy

import (
	"net/http"
	"testing"
)

func TestAGYNativeRegistrationIsolation(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactOn, ArchiveEnabled: true, ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.AGYNativeEnabled() {
		t.Fatal("native compact disabled")
	}
	s.RegisterAGYNative("native")
	if !s.IsAGYNative("native") {
		t.Fatal("token not registered")
	}
	if !s.RegisterConversation("native", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "session", true) {
		t.Fatal("conversation registration failed")
	}
	for _, path := range []string{"/p/native/v1/messages", "/p/native/context/read?archive=abcdef012345abcdef012345.txt"} {
		status, _, _ := proxyRead(t, s, path, nil)
		if status != http.StatusForbidden {
			t.Fatalf("%s: status %d", path, status)
		}
	}
	s.RegisterSessionWithKey("native", "http://127.0.0.1:1", "other")
	if s.IsAGYNative("native") {
		t.Fatal("replaced token remains native")
	}
	s.UnregisterSession("native")
}
