package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAGYCompactCommandPostsAndReturnsOverwriteResult(t *testing.T) {
	const token = "0123abcdef"
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/agy/post-tool-use" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("unexpected authorization header %q", r.Header.Get("Authorization"))
		}
		gotBody, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"overwriteResult":"compacted"}`)
	}))
	defer server.Close()
	port := strings.TrimPrefix(server.URL, "http://127.0.0.1:")
	var stdout bytes.Buffer
	if !runAGYCompactCommand([]string{"--internal-agy-compact"}, strings.NewReader(`{"tool":"run_command"}`), &stdout, func(key string) string {
		switch key {
		case "MINDFS_AGY_COMPACT_PORT":
			return port
		case "MINDFS_AGY_COMPACT_TOKEN":
			return token
		default:
			return ""
		}
	}) {
		t.Fatal("internal command was not handled")
	}
	if stdout.String() != `{"overwriteResult":"compacted"}`+"\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if string(gotBody) != `{"tool":"run_command"}` {
		t.Fatalf("request body = %q", gotBody)
	}
}

func TestAGYCompactCommandFailsClosed(t *testing.T) {
	cases := []struct {
		name, body, port, token string
	}{
		{"missing port", `{}`, "", "ab"},
		{"bad port", `{}`, "0", "ab"},
		{"bad token", `{}`, "1", "not-hex"},
		{"invalid json", `[]`, "1", "ab"},
		{"trailing json", `{} {}`, "1", "ab"},
		{"oversize input", `{"x":"` + strings.Repeat("x", 2<<20) + `"}`, "1", "ab"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if !runAGYCompactCommand([]string{"--internal-agy-compact"}, strings.NewReader(tc.body), &out, func(key string) string {
				if key == "MINDFS_AGY_COMPACT_PORT" {
					return tc.port
				}
				if key == "MINDFS_AGY_COMPACT_TOKEN" {
					return tc.token
				}
				return ""
			}) {
				t.Fatal("command was not handled")
			}
			if out.String() != "{}\n" {
				t.Fatalf("stdout = %q", out.String())
			}
		})
	}
}

func TestAGYCompactCommandDoesNotFollowRedirectOrUseProxy(t *testing.T) {
	redirected := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected = true }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/agy/post-tool-use", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	port := strings.TrimPrefix(redirect.URL, "http://127.0.0.1:")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	var out bytes.Buffer
	runAGYCompactCommand([]string{"--internal-agy-compact"}, strings.NewReader(`{}`), &out, func(key string) string {
		if key == "MINDFS_AGY_COMPACT_PORT" {
			return port
		}
		if key == "MINDFS_AGY_COMPACT_TOKEN" {
			return "abcd"
		}
		return ""
	})
	if redirected {
		t.Fatal("redirect target received request")
	}
	if out.String() != "{}\n" {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestAGYCompactCommandResponseValidationAndLimit(t *testing.T) {
	cases := []struct{ name, response string }{
		{"empty", `{"overwriteResult":""}`},
		{"wrong type", `{"overwriteResult":12}`},
		{"malformed", `{"overwriteResult":`},
		{"array", `[]`},
		{"too large", `{"overwriteResult":"` + strings.Repeat("x", 64<<10) + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, tc.response) }))
			defer srv.Close()
			port := strings.TrimPrefix(srv.URL, "http://127.0.0.1:")
			var out bytes.Buffer
			runAGYCompactCommand([]string{"--internal-agy-compact"}, strings.NewReader(`{}`), &out, func(key string) string {
				if key == "MINDFS_AGY_COMPACT_PORT" {
					return port
				}
				if key == "MINDFS_AGY_COMPACT_TOKEN" {
					return "abcd"
				}
				return ""
			})
			if out.String() != "{}\n" {
				t.Fatalf("stdout = %q", out.String())
			}
		})
	}
}

func TestAGYCompactInternalFlagIsNotSurfaceVerb(t *testing.T) {
	inventory := currentSurfaceInventory()
	for _, verb := range inventory.CLIVerbs {
		if strings.Contains(verb, "agy") || strings.Contains(verb, "compact") {
			t.Fatalf("internal command leaked into CLI verbs: %v", inventory.CLIVerbs)
		}
	}
}
