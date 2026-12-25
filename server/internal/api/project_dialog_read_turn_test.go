package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/kanban"
)

func TestLCDialogReadTurnAPIBinding(t *testing.T) {
	// A 侧只验证项目上下文工具绑定能承载可信服务侧注入的只读工具；
	// 不暴露 HTTP/WS 真实对话接线。
	dir := t.TempDir()
	note := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(note, []byte("hello-from-project-dialog"), 0o644); err != nil {
		t.Fatalf("write note: %v", err)
	}
	b := newRouterToolBindings()
	specs := []kanban.RouterToolSpec{{
		Name:   "router_read_file",
		Class:  kanban.RouterToolRead,
		Action: "read_file",
		Object: kanban.RouterToolTask,
		Handler: func(_ context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Path string `json:"path"`
			}
			_ = json.Unmarshal(raw, &args)
			if args.Path != "note.txt" {
				return "", os.ErrNotExist
			}
			bs, err := os.ReadFile(note)
			if err != nil {
				return "", err
			}
			return string(bs), nil
		},
	}}
	validated := 0
	wrapped, end := b.BeginTurn("dialog:msg-1", specs, func(_ context.Context, toolName string) error {
		validated++
		if toolName != "router_read_file" {
			t.Fatalf("tool=%q", toolName)
		}
		return nil
	})
	defer end()
	if len(wrapped) != 1 || wrapped[0].Name != "router_read_file" {
		t.Fatalf("wrapped=%v", wrapped)
	}
	out, err := wrapped[0].Handler(context.Background(), json.RawMessage(`{"path":"note.txt"}`))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if !strings.Contains(out, "hello-from-project-dialog") {
		t.Fatalf("out=%q", out)
	}
	if validated != 1 {
		t.Fatalf("validated=%d, want 1", validated)
	}

	// 旧回调不可再执行。
	end()
	if _, err := wrapped[0].Handler(context.Background(), json.RawMessage(`{"path":"note.txt"}`)); err == nil {
		t.Fatal("stale callback should be rejected")
	}
}
