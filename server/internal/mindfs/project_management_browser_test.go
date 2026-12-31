package mindfs

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectOfflineBrowser(t *testing.T) {
	dir := t.TempDir()
	if _, err := runProjectBrowser(t.Context(), dir); err == nil {
		t.Fatal("empty site accepted")
	}
	if os.Getenv("MINDFS_TEST_PROJECT_BROWSER") != "1" {
		return
	}
	must(t, os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<body><script>document.body.textContent=["rendered",3+4].join("-")</script></body>`), 0600), "fixture")
	result, err := runProjectBrowser(t.Context(), dir)
	if err != nil || !strings.Contains(result["dom"].(string), "rendered-7") {
		t.Fatalf("%v %v", result, err)
	}
}

func TestProjectCaptureLimits(t *testing.T) {
	// Hide WriterTo to exercise the ReaderFrom optimization in io.Copy.
	source := func(n int) io.Reader { return struct{ io.Reader }{strings.NewReader(strings.Repeat("x", n))} }
	var dom projectDOMBuffer
	if _, err := io.Copy(&dom, source(300<<10)); err != nil || !dom.truncated || dom.buf.Len() != 256<<10 {
		t.Fatalf("dom size=%d err=%v", dom.buf.Len(), err)
	}
	var tree verifyTreeOutput
	if _, err := io.Copy(&tree, source((16<<20)+1)); err == nil || tree.buf.Len() > 16<<20 {
		t.Fatalf("git tree size=%d err=%v", tree.buf.Len(), err)
	}
}
