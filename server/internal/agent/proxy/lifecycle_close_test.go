package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A proxy handler finishes writing its post-response bookkeeping (fold ledger,
// usage records) after the client may already have read the response body.
// Close must therefore wait for handlers, not just close the listener, or a
// caller that removes the archive directory right after Close races the write.
func TestHTTPLifecycleWaitWaitsForInFlightHandlers(t *testing.T) {
	var lc httpLifecycle
	entered := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	h := lc.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		close(finished)
		w.WriteHeader(http.StatusNoContent)
	}))

	go h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("handler did not start")
	}

	waited := make(chan struct{})
	go func() {
		lc.wait()
		close(waited)
	}()
	select {
	case <-waited:
		t.Fatal("wait returned while a handler was still running")
	case <-time.After(20 * time.Millisecond):
	}

	close(release)
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("wait did not return after the handler finished")
	}
	select {
	case <-finished:
	default:
		t.Fatal("wait returned before the handler finished")
	}

	// Once closed, no new handler may start work behind wait's back.
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("request after close status = %d, want 503", rr.Code)
	}
}
