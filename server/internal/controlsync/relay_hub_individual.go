package controlsync

import (
	"context"
	"net"
	"strings"
	"time"
)

// AttachIndividuallyAuthenticated marks a channel whose own handshake was
// verified using this instance’s individual relay credential.
func (h *RelayHub) AttachIndividuallyAuthenticated(instanceID string, conn net.Conn) bool {
	if h == nil || conn == nil {
		return false
	}
	h.mu.Lock()
	edge := h.edges[strings.TrimSpace(instanceID)]
	h.mu.Unlock()
	if edge == nil {
		return false
	}
	return edge.attach(conn, true)
}

// AcquireIndividuallyAuthenticated never returns legacy shared-token channels.
func (h *RelayHub) AcquireIndividuallyAuthenticated(ctx context.Context, instanceID string) (net.Conn, error) {
	if h == nil {
		return nil, ErrRelayOffline
	}
	h.mu.Lock()
	edge := h.edges[strings.TrimSpace(instanceID)]
	h.mu.Unlock()
	if edge == nil {
		return nil, ErrRelayOffline
	}
	return edge.acquireAuthenticated(ctx)
}

// acquireAuthenticated filters on each data channel, not just the control
// connection: legacy peers can otherwise attach a channel to a known instance.
func (e *relayEdge) acquireAuthenticated(ctx context.Context) (net.Conn, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	count := len(e.idle)
	skipped := make([]relayIdleConn, 0, count)
	defer func() {
		for _, item := range skipped {
			e.mu.Lock()
			if e.closed {
				_ = item.conn.Close()
			} else {
				select {
				case e.idle <- item:
				default:
					_ = item.conn.Close()
				}
			}
			e.mu.Unlock()
		}
	}()
	for i := 0; i < count; i++ {
		select {
		case item := <-e.idle:
			if item.conn == nil {
				return nil, ErrRelayOffline
			}
			if e.idleTTL > 0 && time.Since(item.since) >= e.idleTTL {
				_ = item.conn.Close()
				continue
			}
			if item.individuallyAuthenticated {
				return item.conn, nil
			}
			skipped = append(skipped, item)
		default:
			return nil, ErrRelayBusy
		}
	}
	return nil, ErrRelayBusy
}
