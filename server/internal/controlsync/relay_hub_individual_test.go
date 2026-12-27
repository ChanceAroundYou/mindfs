package controlsync

import (
	"context"
	"testing"
)

func TestRelayHubAcquireIndividualRejectsLegacyChannel(t *testing.T) {
	h := NewRelayHub()
	if _, err := h.Register("node", "node", 2); err != nil {
		t.Fatal(err)
	}
	legacy, verified := &fakeConn{}, &fakeConn{}
	if !h.Attach("node", legacy) || !h.AttachIndividuallyAuthenticated("node", verified) {
		t.Fatal("attach failed")
	}
	got, err := h.AcquireIndividuallyAuthenticated(context.Background(), "node")
	if err != nil || got != verified {
		t.Fatalf("got %v, %v", got, err)
	}
	if legacy.closed {
		t.Fatal("legacy channel was closed")
	}
	got, err = h.Acquire(context.Background(), "node")
	if err != nil || got != legacy {
		t.Fatalf("legacy channel unavailable: %v, %v", got, err)
	}
}
