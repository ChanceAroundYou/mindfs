package update

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// 更新源可插拔（G-ZY）：一条管线，上游可不同。
// 缺省必须是今天的 GitHub 形状——镜像没配时行为零变化，这是「不配 = 旧行为」的底线。

func TestServiceDefaultsToGitHubBases(t *testing.T) {
	s := NewService("a9gent/mindfs", "1.0.0", "/usr/bin/mindfs", nil, 0)
	if got := s.releaseBaseURL(); got != "https://github.com/a9gent/mindfs" {
		t.Fatalf("releaseBaseURL default = %q", got)
	}
	if got := s.rawBaseURL(); got != "https://raw.githubusercontent.com/a9gent/mindfs/main" {
		t.Fatalf("rawBaseURL default = %q", got)
	}
}

func TestWithSourcesOverridesBothBases(t *testing.T) {
	s := NewService("a9gent/mindfs", "1.0.0", "/usr/bin/mindfs", nil, 0).
		WithSources("http://192.168.1.6:8080/mindfs", "http://192.168.1.6:8080/mindfs/raw")
	if got := s.releaseBaseURL(); got != "http://192.168.1.6:8080/mindfs" {
		t.Fatalf("releaseBaseURL override = %q", got)
	}
	if got := s.rawBaseURL(); got != "http://192.168.1.6:8080/mindfs/raw" {
		t.Fatalf("rawBaseURL override = %q", got)
	}
}

func TestEmptyOverrideKeepsGitHubDefault(t *testing.T) {
	// 只配一个源时另一个必须仍是 GitHub，不能被空串带歪成相对路径。
	s := NewService("a9gent/mindfs", "1.0.0", "/usr/bin/mindfs", nil, 0).
		WithSources("  ", "http://mirror/raw")
	if got := s.releaseBaseURL(); got != "https://github.com/a9gent/mindfs" {
		t.Fatalf("empty releaseBase must fall back, got %q", got)
	}
	if got := s.rawBaseURL(); got != "http://mirror/raw" {
		t.Fatalf("rawBase override = %q", got)
	}
}

func TestTrailingSlashIsTrimmed(t *testing.T) {
	s := NewService("a9gent/mindfs", "1.0.0", "/usr/bin/mindfs", nil, 0).
		WithSources("http://mirror/mindfs/", "http://mirror/raw/")
	if got := s.releaseManifestURL("v1.2.3"); got != "http://mirror/mindfs/releases/download/v1.2.3/mindfs_v1.2.3_manifest.json" {
		t.Fatalf("manifest URL = %q", got)
	}
}

func TestManifestURLKeepsGitHubFilenameShape(t *testing.T) {
	// 镜像必须能喂 GitHub 形状的客户端：文件名与路径形状不变，只换基址。
	s := NewService("a9gent/mindfs", "1.0.0", "/usr/bin/mindfs", nil, 0)
	github := s.releaseManifestURL("v1.2.3")
	want := "https://github.com/a9gent/mindfs/releases/download/v1.2.3/mindfs_v1.2.3_manifest.json"
	if github != want {
		t.Fatalf("github manifest URL = %q, want %q", github, want)
	}
	mirror := NewService("a9gent/mindfs", "1.0.0", "/usr/bin/mindfs", nil, 0).
		WithSources("http://mirror", "").releaseManifestURL("v1.2.3")
	if got := mirror[len("http://mirror"):]; got != github[len("https://github.com/a9gent/mindfs"):] {
		t.Fatalf("mirror path %q does not match github path %q", got, github[len("https://github.com/a9gent/mindfs"):])
	}
}

func TestReleaseNotesURLStripsLeadingSlash(t *testing.T) {
	s := NewService("a9gent/mindfs", "1.0.0", "/usr/bin/mindfs", nil, 0)
	if got := s.releaseNotesURL("/release-notes.md"); got != "https://raw.githubusercontent.com/a9gent/mindfs/main/release-notes.md" {
		t.Fatalf("releaseNotesURL = %q", got)
	}
}

// 正文里不许再出现写死的发布域名：源只能经 WithSources / 缺省函数走。
// 这条钉住的是「收成一处」不被后来的补丁重新散开。
func TestNoHardcodedReleaseHostOutsideSourceFile(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "source.go" {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("githubusercontent")) || bytes.Contains(data, []byte("github.com")) {
			t.Errorf("%s 里写死了发布域名，应改用 source.go 的基址函数", name)
		}
	}
}
