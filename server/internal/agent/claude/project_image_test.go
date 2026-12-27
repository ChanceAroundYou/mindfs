package claude

import (
	"strings"
	"sync/atomic"
	"testing"
)

func TestProjectImageContentBoundaries(t *testing.T) {
	var used atomic.Int64
	const prefix = "data:image/jpeg;base64,"
	for _, invalid := range []string{"", "https://example.invalid/shot.jpg", "data:image/png;base64,/9j/", prefix + "/9j/!", prefix + "AAAA", prefix + "/9j/" + strings.Repeat("A", 4<<20)} {
		if _, err := projectImageContent(invalid, &used); err == nil || used.Load() != 0 {
			t.Fatal("invalid media accepted or billed")
		}
	}
	const uri = prefix + "/9j/2Q=="
	used.Store((10 << 20) - int64(len(uri)))
	result, err := projectImageContent(uri, &used)
	if err != nil || len(result.Content) != 1 || result.Content[0].Type != projectJPEG || result.Content[0].Text != "" || result.Content[0].Resource != "/9j/2Q==" {
		t.Fatalf("image content: %+v %v", result, err)
	}
	if _, err = projectImageContent(uri, &used); err == nil || err.Error() != "IMAGE_TURN_LIMIT" || used.Load() != 10<<20 {
		t.Fatal("turn limit not enforced")
	}
}
