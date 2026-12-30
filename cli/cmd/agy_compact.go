package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

const (
	agyCompactFlag        = "--internal-agy-compact"
	agyCompactMaxRequest  = 2 << 20
	agyCompactMaxResponse = 64 << 10
	agyCompactTimeout     = 2 * time.Second
)

// runAGYCompactCommand handles AGY's private PostToolUse hook bridge. It never
// writes diagnostics: hooks must fail open and return an empty JSON object.
func runAGYCompactCommand(args []string, stdin io.Reader, stdout io.Writer, getenv func(string) string) bool {
	if len(args) == 0 || args[0] != agyCompactFlag {
		return false
	}
	result := compactAGYToolResult(args, stdin, getenv)
	_, _ = io.WriteString(stdout, result+"\n")
	return true
}

func compactAGYToolResult(args []string, stdin io.Reader, getenv func(string) string) string {
	if len(args) != 1 || stdin == nil || getenv == nil {
		return "{}"
	}
	port, err := strconv.Atoi(getenv("MINDFS_AGY_COMPACT_PORT"))
	if err != nil || port < 1 || port > 65535 {
		return "{}"
	}
	token := getenv("MINDFS_AGY_COMPACT_TOKEN")
	if token == "" || len(token)%2 != 0 {
		return "{}"
	}
	if _, err := hex.DecodeString(token); err != nil {
		return "{}"
	}

	body, err := io.ReadAll(io.LimitReader(stdin, agyCompactMaxRequest+1))
	if err != nil || len(body) == 0 || len(body) > agyCompactMaxRequest {
		return "{}"
	}
	var requestObject map[string]json.RawMessage
	if err := json.Unmarshal(body, &requestObject); err != nil || requestObject == nil {
		return "{}"
	}

	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/agy/post-tool-use"
	request, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "{}"
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	client := &http.Client{
		Transport: transport,
		Timeout:   agyCompactTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer transport.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return "{}"
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "{}"
	}
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, agyCompactMaxResponse+1))
	if err != nil || len(responseBody) == 0 || len(responseBody) > agyCompactMaxResponse {
		return "{}"
	}
	var responseObject map[string]json.RawMessage
	if err := json.Unmarshal(responseBody, &responseObject); err != nil || responseObject == nil {
		return "{}"
	}
	var overwriteResult string
	if raw, ok := responseObject["overwriteResult"]; !ok || json.Unmarshal(raw, &overwriteResult) != nil || overwriteResult == "" {
		return "{}"
	}
	encoded, err := json.Marshal(struct {
		OverwriteResult string `json:"overwriteResult"`
	}{OverwriteResult: overwriteResult})
	if err != nil {
		return "{}"
	}
	return string(encoded)
}
