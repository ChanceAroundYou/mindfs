package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type captureIDs struct{ ids []string }

func (c *captureIDs) RoundTrip(r *http.Request) (*http.Response, error) {
	c.ids = append(c.ids, r.Header.Get("X-MindFS-Request-ID"))
	return &http.Response{Body: io.NopCloser(strings.NewReader("{}")), StatusCode: 200}, nil
}
func TestSessionChannelRequestID(t *testing.T) {
	g, rest, err := extractAgentCLIGlobals([]string{"--request-id", "round-1"})
	if err != nil || len(rest) != 0 || g.requestID != "round-1" {
		t.Fatal("missing request id")
	}
	cap := &captureIDs{}
	client := &http.Client{Transport: &receiptTransport{next: cap, id: g.requestID}}
	for _, path := range []string{"a", "b"} {
		resp, err := client.Post("http://localhost/"+path, "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if cap.ids[0] != "round-1" || cap.ids[1] == cap.ids[0] {
		t.Fatal("lost or reused id")
	}
}

type truncatedWrite struct{}

func (truncatedWrite) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{Header: make(http.Header), StatusCode: 200, Body: io.NopCloser(strings.NewReader("{"))}, nil
}
func TestSessionChannelRequestBodyError(t *testing.T) {
	c := &agentCLIClient{baseURL: "http://localhost", http: &http.Client{Transport: &receiptTransport{next: truncatedWrite{}, id: "stable-17"}}}
	var out map[string]any
	if _, err := c.Do(t.Context(), "POST", "/local/api/agent/tasks", map[string]any{}, &out); err == nil || !strings.Contains(err.Error(), "stable-17") {
		t.Fatal("request id not returned after truncation")
	}
}
