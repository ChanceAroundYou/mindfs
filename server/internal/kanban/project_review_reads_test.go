package kanban

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestProjectReviewReads(t *testing.T) {
	base := ProjectDeliveryBaseline{Scope: `["a.txt","b.txt"]`}
	page := func(r *projectReviewReads, path, content string, offset, size int, redacted bool) {
		args, _ := json.Marshal(map[string]any{"path": path, "offset": offset, "max_bytes": 100})
		end := offset + len(content)
		out, _ := json.Marshal(map[string]any{"path": path, "content": content, "offset": offset, "next_offset": end, "size": size, "truncated": end < size, "redacted": redacted})
		r.observe(args, string(out))
	}
	tests := []struct {
		name    string
		reads   func(*projectReviewReads)
		missing string
	}{
		{"full", func(r *projectReviewReads) {
			page(r, "a.txt", "hello", 0, 5, false)
			page(r, "b.txt", "world", 0, 5, false)
		}, ""},
		{"pages out of order", func(r *projectReviewReads) {
			page(r, "a.txt", "llo", 2, 5, false)
			page(r, "a.txt", "he", 0, 5, false)
			page(r, "b.txt", "world", 0, 5, false)
		}, ""},
		{"gap", func(r *projectReviewReads) { page(r, "a.txt", "he", 0, 5, false); page(r, "a.txt", "lo", 3, 5, false) }, "a.txt"},
		{"truncated", func(r *projectReviewReads) { page(r, "a.txt", "he", 0, 5, false) }, "a.txt"},
		{"scope outside", func(r *projectReviewReads) { page(r, "other", "hello", 0, 5, false) }, "a.txt"},
		{"redacted", func(r *projectReviewReads) { page(r, "a.txt", "hello", 0, 5, true) }, "a.txt"},
		{"blank", func(r *projectReviewReads) { page(r, "a.txt", "  \n", 0, 3, false) }, "a.txt"},
		{"missing second", func(r *projectReviewReads) { page(r, "a.txt", "hello", 0, 5, false) }, "b.txt"},
		{"changed size", func(r *projectReviewReads) {
			page(r, "a.txt", "hello", 0, 5, false)
			page(r, "a.txt", "helloo", 0, 6, false)
		}, "a.txt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r projectReviewReads
			tt.reads(&r)
			err := r.verify(base)
			if tt.missing == "" && err != nil {
				t.Fatal(err)
			}
			if tt.missing != "" && (err == nil || !strings.Contains(err.Error(), tt.missing)) {
				t.Fatalf("error = %v, want %s", err, tt.missing)
			}
		})
	}
}

func TestProjectReviewReadsRejectsInvalidResponses(t *testing.T) {
	base := ProjectDeliveryBaseline{Scope: `["a"]`}
	cases := []string{
		`{}`, `{"path":"a","content":"abc","offset":0,"next_offset":3,"size":3,"truncated":false}`,
		`{"path":"b","content":"abc","offset":0,"next_offset":3,"size":3,"truncated":false,"redacted":false}`,
		`{"path":"a","content":"ab","offset":0,"next_offset":3,"size":3,"truncated":false,"redacted":false}`,
		`{"path":"a","content":"abc","offset":0,"next_offset":3,"size":9,"truncated":false,"redacted":false}`,
	}
	for i, out := range cases {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			var r projectReviewReads
			r.observe(json.RawMessage(`{"path":"a"}`), out)
			if err := r.verify(base); err == nil {
				t.Fatal("accepted invalid read")
			}
		})
	}
	var r projectReviewReads
	if err := r.verify(ProjectDeliveryBaseline{}); err != nil {
		t.Fatal(err)
	}
}
