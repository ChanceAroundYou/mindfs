package agentgw

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestWriteReceiptSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receipts.db")
	s, err := OpenReceipts(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var count atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, err := s.Claim(ctx, "owner", "key", "hash")
			if err != nil {
				t.Error(err)
			}
			if got.New {
				count.Add(1)
			}
		})
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatal("concurrent duplicate admitted")
	}
	if _, err := s.Claim(ctx, "owner", "key", "different"); !errors.Is(err, ErrWriteConflict) {
		t.Fatal("changed body accepted")
	}
	if _, err := s.Claim(ctx, "owner", "lost", "hash"); err != nil {
		t.Fatal(err)
	}
	if err := s.Complete(ctx, "owner", "key", 202); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = OpenReceipts(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for key, want := range map[string]int{"key": 202, "lost": 0} {
		got, err := s.Claim(ctx, "owner", key, "hash")
		if err != nil || got.New || got.Status != want {
			t.Fatalf("reopen %s %+v %v", key, got, err)
		}
	}
}

type uncertainTransport struct{ calls int }

func (t *uncertainTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.calls++
	return nil, errors.New("response lost")
}
func TestNoRelayReplayAfterUncertainWrite(t *testing.T) {
	tr := &uncertainTransport{}
	r := &Router{cfg: RouterConfig{Nodes: func() []Node {
		return []Node{{Name: "other", URL: "https://direct.invalid", RelayURL: "https://relay.invalid"}}
	}}, client: &http.Client{Transport: tr}}
	_, err := r.DoNode(context.Background(), "u", "other", "POST", "/api/tasks", []byte("{}"))
	if err == nil || tr.calls != 1 {
		t.Fatalf("ambiguous write sent %d times", tr.calls)
	}
	tr.calls = 0
	_, _ = r.DoNode(context.Background(), "u", "other", "GET", "/api/tasks", nil)
	if tr.calls != 2 {
		t.Fatal("read fallback lost")
	}
}
