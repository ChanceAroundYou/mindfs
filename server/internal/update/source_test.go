package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// 更新源可插拔（G-ZY）：一条管线，上游可不同。
// 缺省必须是今天的 GitHub 形状——镜像没配时行为零变化，这是「不配 = 旧行为」的底线。
// 期望值按 source.go 的常量拼装，不在测试里把仓库名与发布域名再写死一遍
// （仓库身份只有一个来源：internal/deploy.ReleaseRepo）。

func TestServiceDefaultsToGitHubBases(t *testing.T) {
	s := NewService(testReleaseRepo, "1.0.0", "/usr/bin/mindfs", nil, 0)
	if got := s.releaseBaseURL(); got != defaultReleaseHost+testReleaseRepo {
		t.Fatalf("releaseBaseURL default = %q", got)
	}
	if got := s.rawBaseURL(); got != defaultRawHost+testReleaseRepo+"/main" {
		t.Fatalf("rawBaseURL default = %q", got)
	}
}

func TestWithSourcesOverridesBothBases(t *testing.T) {
	s := NewService(testReleaseRepo, "1.0.0", "/usr/bin/mindfs", nil, 0).
		WithSources("http://192.168.1.6:8080/mindfs", "http://192.168.1.6:8080/mindfs/raw")
	if got := s.releaseBaseURL(); got != "http://192.168.1.6:8080/mindfs" {
		t.Fatalf("releaseBaseURL override = %q", got)
	}
	if got := s.rawBaseURL(); got != "http://192.168.1.6:8080/mindfs/raw" {
		t.Fatalf("rawBaseURL override = %q", got)
	}
}

func TestEmptyOverrideKeepsDefault(t *testing.T) {
	// 只配一个源时另一个必须仍是缺省，不能被空串带歪成相对路径。
	s := NewService(testReleaseRepo, "1.0.0", "/usr/bin/mindfs", nil, 0).
		WithSources("  ", "http://mirror/raw")
	if got := s.releaseBaseURL(); got != defaultReleaseHost+testReleaseRepo {
		t.Fatalf("empty releaseBase must fall back, got %q", got)
	}
	if got := s.rawBaseURL(); got != "http://mirror/raw" {
		t.Fatalf("rawBase override = %q", got)
	}
}

func TestTrailingSlashIsTrimmed(t *testing.T) {
	s := NewService(testReleaseRepo, "1.0.0", "/usr/bin/mindfs", nil, 0).
		WithSources("http://mirror/mindfs/", "http://mirror/raw/")
	if got := s.releaseManifestURL("v1.2.3"); got != "http://mirror/mindfs/releases/download/v1.2.3/mindfs_v1.2.3_manifest.json" {
		t.Fatalf("manifest URL = %q", got)
	}
}

func TestManifestURLKeepsSamePathShapeAsDefaultSource(t *testing.T) {
	// 镜像只换基址：路径形状（含 manifest 文件名）必须与缺省源逐字相同，
	// 否则同一个镜像喂不了 GitHub 形状的客户端。
	github := NewService(testReleaseRepo, "1.0.0", "/usr/bin/mindfs", nil, 0).releaseManifestURL("v1.2.3")
	defaultBase := defaultReleaseHost + testReleaseRepo
	if !strings.HasPrefix(github, defaultBase) {
		t.Fatalf("manifest URL %q 不在缺省基址 %q 下", github, defaultBase)
	}
	tail := github[len(defaultBase):]
	mirror := NewService(testReleaseRepo, "1.0.0", "/usr/bin/mindfs", nil, 0).
		WithSources("http://mirror", "").releaseManifestURL("v1.2.3")
	if got := strings.TrimPrefix(mirror, "http://mirror"); got != tail {
		t.Fatalf("mirror path %q does not match default path %q", got, tail)
	}
}

func TestReleaseNotesURLStripsLeadingSlash(t *testing.T) {
	s := NewService(testReleaseRepo, "1.0.0", "/usr/bin/mindfs", nil, 0)
	if got := s.releaseNotesURL("/release-notes.md"); got != s.rawBaseURL()+"/release-notes.md" {
		t.Fatalf("releaseNotesURL = %q", got)
	}
}

// 端到端：镜像喂同一份签名 manifest，校验链路必须照旧通过。
// 这条钉住「换源不等于降安全性」——不是靠 URL 拼对了，而是真跑通验签。
func TestMirrorServesSameSignedManifest(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	restoreReleasePublicKey(t, base64.StdEncoding.EncodeToString(publicKey))

	payload := []byte(`{"version":"v1.2.3","repo":"` + testReleaseRepo + `","artifacts":[{"name":"mindfs_v1.2.3_linux_amd64.tar.gz","sha256":"` + strings.Repeat("a", 64) + `","size":123}]}` + "\n")
	body := signedManifestBody(t, payload, ed25519.Sign(privateKey, payload))

	s := NewService(testReleaseRepo, "v1.2.2", "/tmp/bin/mindfs", nil, time.Hour).
		WithSources("http://mirror.lan/mindfs", "")
	s.client = &http.Client{Transport: staticTransport{
		// 只镜像这一个键；任何漏回缺省源的请求都会 404 失败。
		s.releaseManifestURL("v1.2.3"): body,
	}}

	manifest, err := s.fetchAndVerifyManifest(context.Background(), "v1.2.3")
	if err != nil {
		t.Fatalf("镜像源验签失败: %v", err)
	}
	if got := manifest.Artifacts[0].Name; got != "mindfs_v1.2.3_linux_amd64.tar.gz" {
		t.Fatalf("artifact name = %q", got)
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
