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
			id, ok := resolveChannelCaller(channels, conn, isTaskReportPost(r))
			q := r.URL.Query()
			if !ok || len(r.Header.Values("Cookie")) != 0 || !strings.HasPrefix(r.URL.Path, "/local/api/agent/") || path.Clean(r.URL.Path) != r.URL.Path ||
				r.URL.RawPath != "" || r.URL.IsAbs() || len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values(callerTokenHeaderName)) != 0 ||
				len(q["user"]) > 1 || q.Get("user") != "" && q.Get("user") != id.UserID {
				http.Error(w, "session_channel_unverified", http.StatusForbidden)
				return
			}
			q.Set("user", id.UserID)
			r.URL.RawQuery = q.Encode()
			serveSessionRequest(w, r.WithContext(context.WithValue(r.Context(), sessionCallerKey{}, id)), id, channels.Receipts, next)
		}),
	}
	srv.SetKeepAlivesEnabled(false)
	return srv
}

func isTaskReportPost(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/local/api/agent/tasks/")
	id, suffix, found := strings.Cut(rest, "/")
	return ok && found && id != "" && suffix == "messages"
}

func resolveChannelCaller(ch *agentgw.SessionChannels, conn net.Conn, report bool) (agentgw.CallerIdentity, bool) {
	if ch == nil {
		return agentgw.CallerIdentity{}, false
	}
	if ch.LocalUser.Role == agentgw.RoleLocalCLI && ch.LocalUser.UserID != "" && sessionipc.VerifiedLogin(conn) {
		return ch.LocalUser, true
	}
	pid, err := sessionipc.RuntimePID(conn)
	if err != nil {
		return agentgw.CallerIdentity{}, false
	}
	if report {
		return ch.ResolveReport(pid)
	}
	return ch.Resolve(pid)
}
