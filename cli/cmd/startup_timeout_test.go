package main

import (
	"testing"
	"time"
)

func TestStartupReadyTimeout(t *testing.T) {
	if got := startupReadyTimeout(true); got != 120*time.Second {
		t.Fatalf("foreground timeout = %s, want 120s", got)
	}
	if got := startupReadyTimeout(false); got != 8*time.Second {
		t.Fatalf("interactive timeout = %s, want 8s", got)
	}
}
