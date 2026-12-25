package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"time"

	"mindfs/server/internal/agentgw"
)

const requestIDHeader = "X-MindFS-Request-ID"

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,95}$`)

type receiptWriter struct {
	http.ResponseWriter
	status int
}

func (w *receiptWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *receiptWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}
func (w *receiptWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func digestFields(parts ...any) string {
	raw, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// Only the original authenticated scope can inspect a receipt. No response
// payload or approval is replayed, even if permissions changed in the meantime.
func serveSessionRequest(w http.ResponseWriter, r *http.Request, id agentgw.CallerIdentity, store *agentgw.Receipts, next http.Handler) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		next.ServeHTTP(w, r)
		return
	}
	key := r.Header.Get(requestIDHeader)
	if len(r.Header.Values(requestIDHeader)) != 1 || !validRequestID.MatchString(key) {
		http.Error(w, "request_id_required", 400)
		return
	}
	if store == nil {
		http.Error(w, "receipt_store_unavailable", 503)
		return
	}
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, localMaxBody))
	if err != nil {
		http.Error(w, "invalid_request_body", 400)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(payload))
	owner := digestFields(id.UserID, id.Role, id.NodeName, id.RootID, id.SessionKey, id.TaskID, id.RunflowID, id.RunflowNodeID)
	digest := digestFields(r.Method, r.URL.RequestURI(), sha256.Sum256(payload), r.Header.Values(actionIDHeaderName), r.Header.Values(approvalHeaderName), r.Header.Values(decisionVersionHeaderName))
	receipt, err := store.Claim(r.Context(), owner, key, digest)
	w.Header().Set(requestIDHeader, key)
	if errors.Is(err, agentgw.ErrWriteConflict) {
		respondJSON(w, 409, map[string]any{"error": "request_id_conflict", "request_id": key})
		return
	}
	if err != nil {
		http.Error(w, "receipt_store_unavailable", 503)
		return
	}
	if !receipt.New {
		code := "request_already_recorded"
		if receipt.Status == 0 {
			code = "request_outcome_unknown"
		}
		respondJSON(w, 409, map[string]any{"error": fmt.Sprintf("%s request_id=%s original_http_status=%d", code, key, receipt.Status), "code": code, "request_id": key, "original_http_status": receipt.Status})
		return
	}
	capture := &receiptWriter{ResponseWriter: w}
	next.ServeHTTP(capture, r.WithContext(agentgw.WithRequestID(r.Context(), key)))
	if capture.status == 0 {
		capture.status = http.StatusOK
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err = store.Complete(ctx, owner, key, capture.status); err != nil {
		log.Printf("[agentgw] unable to finalize receipt id=%s", key)
	}
}
