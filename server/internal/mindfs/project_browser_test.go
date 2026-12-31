package mindfs

import (
	"archive/zip"
	"bytes"
	"image"
	"image/png"
	"os"
	"strings"
	"testing"
)

func TestProjectBrowserInspect(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	events, _ := w.Create("0-trace.trace")
	events.Write([]byte(`{"type":"console","messageType":"error","text":"TRACE-TEST","args":["not-in-output"]}
{"type":"event","method":"pageError","params":{"error":{"error":{"message":"app failed","stack":"not-in-output"}}}}
{"type":"frame-snapshot","snapshot":{"isMainFrame":true,"html":["HTML",{},["SCRIPT",{},"not-in-output"],["INPUT",{"value":"not-in-output"}],["BUTTON",{},"Check"],[[1,3]]]}}
{"type":"screencast-frame","sha1":"pic.jpeg","width":120,"height":60}
`))
	img, _ := w.Create("resources/pic.jpeg")
	if err := png.Encode(img, image.NewRGBA(image.Rect(0, 0, 120, 60))); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	if path := os.Getenv("MINDFS_TEST_PLAYWRIGHT_TRACE"); path != "" {
		var err error
		data, err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	result, err := inspectProjectTrace(t.Context(), data, 0, 0)
	if err != nil || !strings.Contains(result, "TRACE-TEST") || !strings.Contains(result, "app failed") || !strings.Contains(result, "Check") || strings.Contains(result, "not-in-output") {
		t.Fatal(result, err)
	}
	if view, err := inspectProjectTrace(t.Context(), data, 0, 1); err != nil || !strings.HasPrefix(view, "data:image/jpeg;base64,") {
		t.Fatal(err)
	}
	if _, err := inspectProjectTrace(t.Context(), data, 0, 9999); err == nil {
		t.Fatal("accepted invalid frame")
	}
	if _, err := inspectProjectTrace(t.Context(), []byte("https://invalid"), 0, 0); err == nil {
		t.Fatal("expected a trace")
	}
}
