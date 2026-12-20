package kanban

import (
	"bytes"
	"log"
	"testing"
)

// MINDFS_KANBAN_DEBUG 决定信息性诊断日志是否输出；错误与状态变化日志
// 不走这个开关（kanban_log.go 的约定）。
func TestKanbanDebugFromEnv(t *testing.T) {
	for _, v := range []string{"1", "true", "TRUE", "yes", "on", " on "} {
		t.Setenv("MINDFS_KANBAN_DEBUG", v)
		if !kanbanDebugFromEnv() {
			t.Fatalf("env %q should enable debug logging", v)
		}
	}
	for _, v := range []string{"", "0", "false", "no", "off", "maybe"} {
		t.Setenv("MINDFS_KANBAN_DEBUG", v)
		if kanbanDebugFromEnv() {
			t.Fatalf("env %q should not enable debug logging", v)
		}
	}
}

func TestKanbanLogDebugfSilentUnlessEnabled(t *testing.T) {
	var buf bytes.Buffer
	origFlag, origOut := kanbanLogDebug, log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() {
		kanbanLogDebug = origFlag
		log.SetOutput(origOut)
	})

	kanbanLogDebug = false
	kanbanLogDebugf("suppressed %d", 1)
	if buf.Len() != 0 {
		t.Fatalf("debug disabled but still logged: %q", buf.String())
	}

	kanbanLogDebug = true
	kanbanLogDebugf("visible %s", "x")
	if !bytes.Contains(buf.Bytes(), []byte("visible x")) {
		t.Fatalf("debug enabled but nothing logged: %q", buf.String())
	}
}