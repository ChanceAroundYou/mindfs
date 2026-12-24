package agentgw

import (
	"context"
	"errors"
	"net/http"

	"mindfs/server/internal/controlsync"
)

// NewGrantRoute 为一次准备、提交、启动独占连接池，避免并发请求换用别的空闲连接。
// 运输层重连时，由目标的连接标识拒绝旧许可。
func (r *Router) NewGrantRoute() (*Router, func(), error) {
	transport, ok := r.client.Transport.(*http.Transport)
	if !ok {
		return nil, nil, errors.New("agentgw: grant transport unavailable")
	}
	pool := transport.Clone()
	client := *r.client
	client.Transport = pool
	client.CheckRedirect = rejectGrantRedirect
	return &Router{cfg: r.cfg, client: &client}, pool.CloseIdleConnections, nil
}

func rejectGrantRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// CheckPrimaryGrant 只能请求配置的主控。断线时不允许边控副本代答。
func (r *Router) CheckPrimaryGrant(ctx context.Context, userID, path string, body []byte, headers map[string]string) (Response, error) {
	if r.cfg.Edge && r.mode() != controlsync.ModeOnline {
		return Response{}, errors.New("agentgw: primary unavailable")
	}
	client := *r.client
	client.CheckRedirect = rejectGrantRedirect
	primary := &Router{client: &client}
	return primary.forward(ctx, r.cfg.PrimaryURL, userID, http.MethodPost, path, body, headers)
}
