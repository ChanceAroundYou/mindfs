package proxy

import (
	"net/http"
	"sync"
)

// httpLifecycle tracks in-flight HTTP handlers so Close can wait for their
// post-response bookkeeping before returning. Closing is gated by the same
// mutex as registration, so no handler can start after wait begins.
type httpLifecycle struct {
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

func (l *httpLifecycle) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			http.Error(w, "proxy shutting down", http.StatusServiceUnavailable)
			return
		}
		l.wg.Add(1)
		l.mu.Unlock()
		defer l.wg.Done()
		next.ServeHTTP(w, r)
	})
}

func (l *httpLifecycle) wait() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.wg.Wait()
}
