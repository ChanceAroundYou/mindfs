package api

import (
	"context"
	"crypto/rand"
	"log"
	"net"
	"net/http"
	"sync"

	"mindfs/server/internal/actionclass"
)

// 连接标识只由接受连接的服务器生成。每个绑定在答复成功前都随连接失效。
type lifecycleConnKey struct{}
type lifecycleConn struct {
	mu       sync.Mutex
	id       string
	closed   bool
	bindings map[string]*actionclass.TargetGate
}

func TrackLifecycleConnections(s *http.Server) {
	var active sync.Map
	s.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		link := &lifecycleConn{}
		active.Store(c, link)
		return context.WithValue(ctx, lifecycleConnKey{}, link)
	}
	s.ConnState = func(c net.Conn, state http.ConnState) {
		if state != http.StateClosed && state != http.StateHijacked {
			return
		}
		v, ok := active.LoadAndDelete(c)
		if !ok {
			return
		}
		link := v.(*lifecycleConn)
		link.mu.Lock()
		link.closed = true
		pending := link.bindings
		link.bindings = nil
		link.mu.Unlock()
		for id, gate := range pending {
			if _, err := gate.Disconnect(context.Background(), id); err != nil {
				log.Printf("[lifecycle] disconnect: %v", err)
			}
		}
	}
}

func lifecycleConnectionID(ctx context.Context, origin string) string {
	link, ok := ctx.Value(lifecycleConnKey{}).(*lifecycleConn)
	if !ok || ctx.Err() != nil {
		return ""
	}
	link.mu.Lock()
	defer link.mu.Unlock()
	if link.closed {
		return ""
	}
	if link.id == "" {
		link.id = rand.Text()
	}
	return link.id + ":" + origin
}

func trackLifecycleGrant(ctx context.Context, id string, gate *actionclass.TargetGate) bool {
	link, ok := ctx.Value(lifecycleConnKey{}).(*lifecycleConn)
	if !ok || id == "" {
		return false
	}
	link.mu.Lock()
	defer link.mu.Unlock()
	if link.closed {
		return false
	}
	if link.bindings == nil {
		link.bindings = make(map[string]*actionclass.TargetGate)
	}
	if gate == nil {
		delete(link.bindings, id)
	} else {
		link.bindings[id] = gate
	}
	return true
}

func lifecycleForwarded(r *http.Request) bool {
	for _, header := range []string{dispatchNodeTokenHeader, lifecycleOriginNodeHeaderName, lifecycleExecutionPermitHeaderName} {
		if len(r.Header.Values(header)) != 0 {
			return true
		}
	}
	return false
}
