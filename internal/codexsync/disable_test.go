package codexsync

import (
	"context"
	"testing"
)

func TestDisableStopsStatusAndManualRequests(t *testing.T) {
	Disable()

	if got := CurrentStatus(); got.State != "disabled" {
		t.Fatalf("CurrentStatus after Disable = %q, want disabled", got.State)
	}
	if got := Request(context.Background()); got.State != "disabled" {
		t.Fatalf("Request after Disable = %q, want disabled", got.State)
	}
	// StartRunner 在 disabled 之后不得重新启动后台同步。
	StartRunner(context.Background(), 0)
	if got := CurrentStatus(); got.State != "disabled" {
		t.Fatalf("CurrentStatus after StartRunner = %q, want disabled", got.State)
	}
}
