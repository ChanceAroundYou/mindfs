package main

import (
	"encoding/json"
	"testing"
)

// 更新源可配置（G-ZY）：config.json 的 update.release_base / update.raw_base。
// 没配 = 空串，服务端回落到 GitHub；只配一个时另一个必须仍是空串。



func TestUpdateSourcesAbsentConfig(t *testing.T) {
	releaseBase, rawBase := updateSources(startupConfig{})
	if releaseBase != "" || rawBase != "" {
		t.Fatalf("没配 update 段却拿到 %q / %q", releaseBase, rawBase)
	}
}

func TestUpdateSourcesFromConfigFile(t *testing.T) {
	var cfg startupConfig
	body := `{"update":{"release_base":"http://192.168.1.6:8080/mindfs","raw_base":"http://192.168.1.6:8080/mindfs/raw"}}`
	if err := json.Unmarshal([]byte(body), &cfg); err != nil {
		t.Fatal(err)
	}
	releaseBase, rawBase := updateSources(cfg)
	if releaseBase != "http://192.168.1.6:8080/mindfs" {
		t.Fatalf("release_base = %q", releaseBase)
	}
	if rawBase != "http://192.168.1.6:8080/mindfs/raw" {
		t.Fatalf("raw_base = %q", rawBase)
	}
}

func TestUpdateSourcesTrimsAndKeepsOthersEmpty(t *testing.T) {
	cfg := startupConfig{Update: &startupUpdateConfig{
		ReleaseBase: stringPtr("  http://mirror/mindfs/  "),
	}}
	releaseBase, rawBase := updateSources(cfg)
	if releaseBase != "http://mirror/mindfs/" {
		t.Fatalf("release_base 未 trim： %q", releaseBase)
	}
	if rawBase != "" {
		t.Fatalf("未配 raw_base 却拿到 %q，会带歪成相对路径", rawBase)
	}
}

func TestUpdateSourcesIgnoresBlankStrings(t *testing.T) {
	// 显式写空串等于没配，不能把「空」当「关掉更新」。
	cfg := startupConfig{Update: &startupUpdateConfig{
		ReleaseBase: stringPtr("   "),
		RawBase:     stringPtr(""),
	}}
	releaseBase, rawBase := updateSources(cfg)
	if releaseBase != "" || rawBase != "" {
		t.Fatalf("空白应视为未配，得到 %q / %q", releaseBase, rawBase)
	}
}