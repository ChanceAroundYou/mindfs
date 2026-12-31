package mindfs

import (
	"bytes"
	"log"
	"testing"
)

// MINDFS_WORKFLOW_DEBUG 决定信息性诊断日志是否输出；错误与状态变化日志
// 不走这个开关（mindfs_log.go 的约定）。
func TestMindfsDebugFromEnv(t *testing.T) {
	for _, v := range []string{"1", "true", "TRUE", "yes", "on", " on "} {
		t.Setenv("MINDFS_WORKFLOW_DEBUG", v)
		if !mindfsDebugFromEnv() {
			t.Fatalf("env %q should enable debug logging", v)
		}
	}
	for _, v := range []string{"", "0", "false", "no", "off", "maybe"} {
		t.Setenv("MINDFS_WORKFLOW_DEBUG", v)
		if mindfsDebugFromEnv() {
			t.Fatalf("env %q should not enable debug logging", v)
		}
	}
}

func TestMindfsLogDebugfSilentUnlessEnabled(t *testing.T) {
	var buf bytes.Buffer
	origFlag, origOut := mindfsLogDebug, log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() {
		mindfsLogDebug = origFlag
		log.SetOutput(origOut)
	})

	mindfsLogDebug = false
	mindfsLogDebugf("suppressed %d", 1)
	if buf.Len() != 0 {
		t.Fatalf("debug disabled but still logged: %q", buf.String())
	}

	mindfsLogDebug = true
	mindfsLogDebugf("visible %s", "x")
	if !bytes.Contains(buf.Bytes(), []byte("visible x")) {
		t.Fatalf("debug enabled but nothing logged: %q", buf.String())
	}
}
