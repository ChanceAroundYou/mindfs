package api

import (
	"context"
	"net"
	"net/http"
	"path"
	"strings"
	"time"

	"mindfs/internal/sessionipc"
	"mindfs/server/internal/agentgw"
)

type sessionConnKey struct{}
type sessionCallerKey struct{}

func sessionCaller(r *http.Request) (agentgw.CallerIdentity, bool) {
	id, ok := r.Context().Value(sessionCallerKey{}).(agentgw.CallerIdentity)
	return id, ok
}

// NewSessionChannelServer serves the existing agent gateway only. It never
// trusts an HTTP identity header or a CLI-provided workspace account.
func NewSessionChannelServer(channels *agentgw.SessionChannels, next http.Handler) *http.Server {
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, MaxHeaderBytes: 64 << 10,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, sessionConnKey{}, c)
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, _ := r.Context().Value(sessionConnKey{}).(net.Conn)
			pid, err := sessionipc.RuntimePID(conn)
			id, ok := channels.Resolve(pid)
			q := r.URL.Query()
			if err != nil || !ok || len(r.Header.Values("Cookie")) != 0 || !strings.HasPrefix(r.URL.Path, "/local/api/agent/") || path.Clean(r.URL.Path) != r.URL.Path ||
				r.URL.RawPath != "" || r.URL.IsAbs() || len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values(callerTokenHeaderName)) != 0 ||
				len(q["user"]) > 1 || q.Get("user") != "" && q.Get("user") != id.UserID {
				http.Error(w, "session_channel_unverified", http.StatusForbidden)
				return
			}
			q.Set("user", id.UserID)
			r.URL.RawQuery = q.Encode()
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionCallerKey{}, id)))
		}),
	}
	srv.SetKeepAlivesEnabled(false)
	return srv
}
