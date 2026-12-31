package proxy

import (
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func TestAGYNativeViewSettingAndHistory(t *testing.T) {
	dir := t.TempDir()
	newServer := func() *Server {
		s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactOn, ArchiveEnabled: true, ArchiveDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := newServer()
	defer s.Close()
	const id = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	s.RegisterAGYNative("token")
	s.RegisterConversation("token", id, "chat", true)
	log := fold.NewFirstForwardLog(s.harnessRuntimeFor(harnessAntigravity).archive.Dir(), "chat")
	log.Append([]fold.FirstForwardRecord{{Name: "old", OriginalBytes: 100, CompactBytes: 10}, {Name: "native", Native: true, OriginalBytes: 200, CompactBytes: 50}, {Name: "bad", Native: true, OriginalBytes: 5, CompactBytes: 7}})
	v := s.AGYNativeCompactSnapshot("token", id, "chat")
	if v.Status != "ready" || v.Results != 1 || v.TotalSavedBytes != 150 || v.LatestSavedBytes != 150 {
		t.Fatalf("view: %+v", v)
	}
	if _, err := s.SetAGYNativeCompactEnabled(false); err != nil {
		t.Fatal(err)
	}
	if v = s.AGYNativeCompactSnapshot("token", id, "chat"); v.Status != "off" || v.Results != 1 {
		t.Fatalf("off: %+v", v)
	}
	s2 := newServer()
	defer s2.Close()
	setting, err := s2.AGYNativeCompactSetting()
	if err != nil || setting.Enabled {
		t.Fatalf("persistence: %+v %v", setting, err)
	}
	if _, err = s2.SetAGYNativeCompactEnabled(true); err != nil {
		t.Fatal(err)
	}
	if v = s.AGYNativeCompactSnapshot("token", id, "other"); v.Status != "unknown" || v.Results != 0 {
		t.Fatalf("binding: %+v", v)
	}
	s.UnregisterConversation("token", id)
	if v = s.AGYNativeCompactSnapshot("", "", "chat"); v.Status != "unknown" || v.Results != 1 {
		t.Fatalf("history: %+v", v)
	}
	path := filepath.Join(s.harnessRuntimeFor(harnessAntigravity).archive.Dir(), "native-compact.json")
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	setting, err = s.AGYNativeCompactSetting()
	if err == nil || setting.Enabled {
		t.Fatalf("bad setting: %+v %v", setting, err)
	}
}

func TestAGYNativeSettingUnavailableAndEmergencyBrake(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name string
		cfg  LiveCompactConfig
	}{
		{"no archive", LiveCompactConfig{Mode: LiveCompactOn}},
		{"off", LiveCompactConfig{Mode: LiveCompactOff, ArchiveEnabled: true, ArchiveDir: dir}},
		{"brake", LiveCompactConfig{Mode: LiveCompactOn, ArchiveEnabled: true, ArchiveDir: dir, DisableFile: filepath.Join(dir, "disable")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "brake" {
				if err := os.WriteFile(tc.cfg.DisableFile, []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			s, err := NewServerWithLiveCompact(tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			setting, err := s.AGYNativeCompactSetting()
			if err != nil || setting.Available {
				t.Fatalf("setting: %+v %v", setting, err)
			}
			if _, err = s.SetAGYNativeCompactEnabled(true); err == nil {
				t.Fatal("unavailable setting write succeeded")
			}
			if tc.cfg.ArchiveDir != "" {
				if _, err := os.Stat(filepath.Join(tc.cfg.ArchiveDir, "antigravity", "native-compact.json")); !os.IsNotExist(err) {
					t.Fatalf("unexpected setting: %v", err)
				}
			}
		})
	}
}
