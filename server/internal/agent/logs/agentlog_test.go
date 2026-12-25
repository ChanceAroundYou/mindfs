package logs

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestRedactRuntime(t *testing.T) {
	for _, line := range []string{
		"[MINDFS_RUNTIME]\nexample",
		"mindfs session list --caller-token 'example'",
		"mindfs --caller-token=example",
		`{"cmd":"MINDFS_CALLER_TOKEN=\\"example\\""}`,
		"X-MindFS-Caller-Token: example",
	} {
		raw := []byte(line)
		got := RedactRuntime(raw)
		if bytes.Contains(got, []byte("example")) || !json.Valid(got) || string(raw) != line {
			t.Fatal("runtime material in diagnostic output or protocol data mutated")
		}
	}
	ordinary := []byte(`{"command":"mindfs status"}`)
	if !bytes.Equal(RedactRuntime(ordinary), ordinary) {
		t.Fatal("unrelated log changed")
	}
}
