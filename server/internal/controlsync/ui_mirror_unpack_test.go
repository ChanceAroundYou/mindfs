package controlsync

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

)

// 清单本身不可信时一律不落盘：路径穿越、坏 JSON、不安全版本号。
func TestUIMirrorRejectsHostileManifest(t *testing.T) {
	cases := []struct {
		name     string
		manifest func() []byte
		wantErr  string
	}{
		{
			name: "路径穿越",
			manifest: func() []byte {
				return mustMarshal(t, &UIManifest{
					BuildVersion:   "v9",
					MinServerBuild: "v1",
					Files:          []UIFile{{Path: "../../etc/passwd", Size: 1, SHA256: shaOf("x")}},
				})
			},
			wantErr: "unsafe path",
		},
		{
			name:     "坏 JSON",
			manifest: func() []byte { return []byte("{not json") },
			wantErr:  "parse ui manifest",
		},
		{
			name: "不安全版本号",
			manifest: func() []byte {
				return mustMarshal(t, &UIManifest{
					BuildVersion:   "../escape",
					MinServerBuild: "v1",
					Files:          []UIFile{{Path: "index.html", Size: 1, SHA256: shaOf("x")}},
				})
			},
			wantErr: "unsafe ui build version",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newUIPrimary(t, uiFiles, "v1.0.0", "v1.0.0")
			p.manifestOverride = tc.manifest
			dir := filepath.Join(t.TempDir(), "ui")
			m := p.mirror(t, dir, "v1.0.0")
			err := m.SyncOnce(context.Background())
			if err == nil {
				t.Fatal("敌意清单必须被拒")
			}
			if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("错误应包含 %q，实际 %v", tc.wantErr, err)
			}
			if m.CurrentDir() != "" {
				t.Fatal("失败时不该激活任何版本")
			}
			// 目录里不能出现被穿越写出去的东西。
			if _, statErr := os.Stat(filepath.Join(filepath.Dir(dir), "escape")); !os.IsNotExist(statErr) {
				t.Fatal("版本号里的 ../ 不能被当成目录名")
			}
		})
	}
}

// 清单合法但包里塞了清单之外的文件 / 符号链接 / 少了文件：一律拒。
func TestUnpackUIBundleRejectsUnexpectedContent(t *testing.T) {
	base := func() *UIManifest {
		return &UIManifest{
			BuildVersion:   "v1",
			MinServerBuild: "v1",
			Files: []UIFile{
				{Path: "index.html", Size: 2, SHA256: shaOf("hi")},
			},
		}
	}
	pack := func(t *testing.T, entries func(tw *tar.Writer)) []byte {
		t.Helper()
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		entries(tw)
		if err := tw.Close(); err != nil {
			t.Fatalf("tar close: %v", err)
		}
		if err := gz.Close(); err != nil {
			t.Fatalf("gzip close: %v", err)
		}
		return buf.Bytes()
	}

	t.Run("清单外的文件", func(t *testing.T) {
		m := base()
		raw := pack(t, func(tw *tar.Writer) {
			writeTarEntry(t, tw, "index.html", "hi")
			writeTarEntry(t, tw, "extra.sh", "rm -rf /")
			writeTarEntry(t, tw, UIManifestName, string(mustMarshal(t, m)))
		})
		err := unpackUIBundle(bytes.NewReader(raw), t.TempDir(), m)
		if err == nil || !strings.Contains(err.Error(), "not in manifest") {
			t.Fatalf("清单外的条目必须被拒，实际 %v", err)
		}
	})

	t.Run("符号链接", func(t *testing.T) {
		m := base()
		raw := pack(t, func(tw *tar.Writer) {
			writeTarEntry(t, tw, "index.html", "hi")
			writeTarSymlink(t, tw, "link", "/etc/passwd")
			writeTarEntry(t, tw, UIManifestName, string(mustMarshal(t, m)))
		})
		err := unpackUIBundle(bytes.NewReader(raw), t.TempDir(), m)
		if err == nil || !strings.Contains(err.Error(), "unsupported type") {
			t.Fatalf("符号链接必须被拒，实际 %v", err)
		}
	})

	t.Run("少了文件", func(t *testing.T) {
		m := base()
		raw := pack(t, func(tw *tar.Writer) {
			writeTarEntry(t, tw, UIManifestName, string(mustMarshal(t, m)))
		})
		err := unpackUIBundle(bytes.NewReader(raw), t.TempDir(), m)
		if err == nil || !strings.Contains(err.Error(), "missing") {
			t.Fatalf("缺文件必须被拒，实际 %v", err)
		}
	})

	t.Run("包里的清单与下载的不一致", func(t *testing.T) {
		m := base()
		other := &UIManifest{BuildVersion: "v2", MinServerBuild: "v1", Files: m.Files}
		raw := pack(t, func(tw *tar.Writer) {
			writeTarEntry(t, tw, "index.html", "hi")
			writeTarEntry(t, tw, UIManifestName, string(mustMarshal(t, other)))
		})
		err := unpackUIBundle(bytes.NewReader(raw), t.TempDir(), m)
		if err == nil || !strings.Contains(err.Error(), "manifest does not match") {
			t.Fatalf("两次请求之间产物被换过必须被拒，实际 %v", err)
		}
	})

	t.Run("路径穿越", func(t *testing.T) {
		m := &UIManifest{BuildVersion: "v1", MinServerBuild: "v1", Files: []UIFile{{Path: "index.html", Size: 2, SHA256: shaOf("hi")}}}
		raw := pack(t, func(tw *tar.Writer) {
			writeTarEntry(t, tw, "index.html", "hi")
			writeTarEntry(t, tw, "../../evil", "x")
			writeTarEntry(t, tw, UIManifestName, string(mustMarshal(t, m)))
		})
		err := unpackUIBundle(bytes.NewReader(raw), t.TempDir(), m)
		if err == nil || !strings.Contains(err.Error(), "unsafe path") {
			t.Fatalf("包内路径穿越必须被拒，实际 %v", err)
		}
	})

	t.Run("正常包能解开", func(t *testing.T) {
		m := base()
		raw := pack(t, func(tw *tar.Writer) {
			writeTarEntry(t, tw, "index.html", "hi")
			writeTarEntry(t, tw, UIManifestName, string(mustMarshal(t, m)))
		})
		dest := t.TempDir()
		if err := unpackUIBundle(bytes.NewReader(raw), dest, m); err != nil {
			t.Fatalf("正常包应能解开: %v", err)
		}
		if body := string(mustRead(t, filepath.Join(dest, "index.html"))); body != "hi" {
			t.Fatalf("内容 = %q", body)
		}
	})
}

// primary_url 必须是 https：这条通道搬的是整套前端产物，明文一律拒绝启动。
func TestNewUIMirrorRequiresHTTPS(t *testing.T) {
	if _, err := NewUIMirror(UIMirrorOptions{Dir: t.TempDir(), PrimaryURL: "http://primary.example", Token: "tok"}); err == nil {
		t.Fatal("http 必须被拒")
	}
	if _, err := NewUIMirror(UIMirrorOptions{Dir: t.TempDir(), PrimaryURL: "https://primary.example"}); err != nil {
		t.Fatalf("https 应通过: %v", err)
	}
	if _, err := NewUIMirror(UIMirrorOptions{PrimaryURL: "https://primary.example"}); err == nil {
		t.Fatal("缺目录必须被拒")
	}
}

func TestValidUIVersionName(t *testing.T) {
	good := []string{"v1.0.0", "v0.5.5-1201-70-gc8069963", "20261122_1200", "a"}
	for _, v := range good {
		if !validUIVersionName(v) {
			t.Fatalf("%q 应合法", v)
		}
	}
	bad := []string{"", ".", "..", "../x", "a/b", `a\b`, "a b", strings.Repeat("x", 65), "v1:2"}
	for _, v := range bad {
		if validUIVersionName(v) {
			t.Fatalf("%q 必须被拒", v)
		}
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return raw
}

func mustMarshal(t *testing.T, m *UIManifest) []byte {
	t.Helper()
	raw, err := MarshalUIManifest(m)
	if err != nil {
		t.Fatalf("MarshalUIManifest: %v", err)
	}
	return raw
}

func writeTarEntry(t *testing.T, tw *tar.Writer, name, body string) {
	t.Helper()
	if err := tw.WriteHeader(&tar.Header{
		Name:     name,
		Mode:     0o644,
		Size:     int64(len(body)),
		Typeflag: tar.TypeReg,
		Format:   tar.FormatPAX,
	}); err != nil {
		t.Fatalf("tar header %q: %v", name, err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatalf("tar write %q: %v", name, err)
	}
}

func writeTarSymlink(t *testing.T, tw *tar.Writer, name, target string) {
	t.Helper()
	if err := tw.WriteHeader(&tar.Header{
		Name:     name,
		Linkname: target,
		Typeflag: tar.TypeSymlink,
		Format:   tar.FormatPAX,
	}); err != nil {
		t.Fatalf("tar symlink %q: %v", name, err)
	}
}
