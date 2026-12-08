package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

// maxProxyBodyBytes bounds how much of a proxied request body we hold in
// memory. Live-compact rewrites a large history down to a few hundred KiB
// before forwarding, so this bound only has to exceed the history the client
// can still resend. It must never be a silent truncation point: a body cut
// mid-JSON fails the fold scan, is forwarded as corrupt JSON, and upstream
// answers `{"detail":"Bad Request"}` on every retry — the client can no longer
// compact, so the thread is stuck for good.
const maxProxyBodyBytes int64 = 128 << 20

// readProxyBody reads at most maxProxyBodyBytes+1 bytes so an over-limit body
// is detectable rather than silently cut. On overflow it returns no body:
// forwarding a truncated JSON document only reproduces the opaque upstream
// error this guard exists to prevent.
func readProxyBody(r io.Reader) (body []byte, oversize bool, err error) {
	return readBodyWithLimit(r, maxProxyBodyBytes)
}

// readBodyWithLimit is readProxyBody with the bound as a parameter so tests can
// exercise the overflow path without allocating the production limit.
func readBodyWithLimit(r io.Reader, limit int64) (body []byte, oversize bool, err error) {
	body, err = io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(body)) > limit {
		return nil, true, nil
	}
	return body, false, nil
}

// writeBodyTooLarge answers an over-limit request with an error the client can
// act on instead of forwarding a truncated body it would only retry. The
// `detail` key matches the Responses error shape Codex already surfaces.
func writeBodyTooLarge(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusRequestEntityTooLarge)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"detail": fmt.Sprintf("request body exceeds %d MiB; compact the conversation or start a new thread", maxProxyBodyBytes>>20),
	})
}

// logUpstreamError records what the passthrough error body cannot: the size
// actually forwarded, the number of image parts, and the provider's request id.
// An upstream 400 is usually just `{"detail":"Bad Request"}`; without these
// numbers that line cannot tell a size rejection from an image or shape one.
func logUpstreamError(route, token string, status int, body []byte, header http.Header) {
	if status < http.StatusBadRequest {
		return
	}
	log.Printf("[proxy] upstream-error route=%s token=%s status=%d req_bytes=%d input_images=%d request_id=%s",
		route, ShortToken(token), status, len(body), countInputImages(body), upstreamRequestID(header))
}

func countInputImages(body []byte) int {
	return bytes.Count(body, []byte(`"input_image"`))
}

func upstreamRequestID(header http.Header) string {
	for _, name := range []string{"x-request-id", "openai-request-id", "x-oai-request-id"} {
		if v := strings.TrimSpace(header.Get(name)); v != "" {
			return v
		}
	}
	return "-"
}
