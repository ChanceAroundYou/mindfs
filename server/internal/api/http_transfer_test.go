package api

import (
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
)

func TestFileTransferRetry(t *testing.T) {
	dir := t.TempDir()
	reg := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	root, err := reg.Upsert(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := &HTTPHandler{AppContext: &AppContext{Dirs: reg}}
	post := func(stage, body string, code int) string {
		r := httptest.NewRequest("POST", "/api/upload?root="+root.ID+"&transfer=0123456789abcdef0123456789abcdef&stage="+stage, strings.NewReader(body))
		w := httptest.NewRecorder()
		h.handleUpload(w, r)
		if w.Code != code {
			t.Fatalf("%s %d %s", stage, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	start := `{"dir":"files","files":[{"name":"one","size":3},{"name":"two","size":2}]}`
	post("start", start, 200)
	post("start", start, 200)
	post("start", strings.Replace(start, "one", "another", 1), 409)
	post("part&offset=0", "abc", 200)
	post("part&offset=0", "abc", 200)
	post("part&offset=0", "bad", 409)
	post("part&offset=4", "e", 409)
	post("finish", "", 409)
	post("part&offset=3", "de", 200)
	receipt := post("finish", "", 200)
	if !strings.Contains(receipt, "files/one") || post("finish", "", 200) != receipt {
		t.Fatal(receipt)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "files"))
	if len(entries) != 2 {
		t.Fatal(entries)
	}
	for name, want := range map[string]string{"one": "abc", "two": "de"} {
		data, err := os.ReadFile(filepath.Join(dir, "files", name))
		if err != nil || string(data) != want {
			t.Fatalf("%s %v", data, err)
		}
	}
	get := func(version string, code int) string {
		r := httptest.NewRequest("GET", "/api/file?root="+root.ID+"&path=files/one&raw=1&download=1&downloadVersion="+url.QueryEscape(version), nil)
		r.Header.Set("Range", "bytes=1-2")
		w := httptest.NewRecorder()
		h.handleFile(w, r)
		if w.Code != code || code == 206 && w.Body.String() != "bc" {
			t.Fatalf("range %d %s", w.Code, w.Body.String())
		}
		return w.Header().Get("ETag")
	}
	if get("", 206) == "" {
		t.Fatal("no version")
	}
	get("stale", 412)
	if err := os.WriteFile(filepath.Join(dir, "files", "empty"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/api/file?root="+root.ID+"&path=files/empty&raw=1&download=1", nil)
	r.Header.Set("Range", "bytes=0-786431")
	w := httptest.NewRecorder()
	h.handleFile(w, r)
	if w.Code != 200 || w.Body.Len() != 0 {
		t.Fatalf("empty: %d %q", w.Code, w.Body.String())
	}
}
