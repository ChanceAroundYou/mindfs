package dispatch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runForTest(t *testing.T, args []string, stdin string, adapter AdapterOptions, registry map[string]Adapter) (int, Receipt, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), Options{
		Args:     args,
		Stdin:    strings.NewReader(stdin),
		Stdout:   &stdout,
		Stderr:   &stderr,
		Adapter:  adapter,
		Registry: registry,
	})
	receipt := Receipt{}
	if out := strings.TrimSpace(stdout.String()); out != "" {
		if err := json.Unmarshal([]byte(out), &receipt); err != nil {
			t.Fatalf("decode receipt: %v\nstdout=%s", err, out)
		}
	}
	return code, receipt, stderr.String()
}

func TestWrongArgumentCountIsRejectedBeforeRunner(t *testing.T) {
	runner := okTurnRunner()
	code, receipt, stderr := runForTest(t, []string{"claude", "haiku"}, "", AdapterOptions{}, turnRegistry(runner))
	if code != ExitUsage {
		t.Fatalf("code=%d want %d; stderr=%s", code, ExitUsage, stderr)
	}
	if !strings.Contains(stderr, "Usage") {
		t.Fatalf("usage not printed: %s", stderr)
	}
	if len(runner.preflights) != 0 || len(runner.runs) != 0 {
		t.Fatalf("runner reached before validation: preflights=%d runs=%d", len(runner.preflights), len(runner.runs))
	}
	if receipt.Status != "" {
		t.Fatalf("usage errors must not produce a receipt: %+v", receipt)
	}
}

func TestUnknownHarnessIsRejectedBeforeRunner(t *testing.T) {
	runner := okTurnRunner()
	code, receipt, _ := runForTest(t, []string{"definitely-not-a-harness", "sonnet", "hello"}, "", AdapterOptions{}, turnRegistry(runner))
	if code != ExitUnknownHarness {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitUnknownHarness, receipt)
	}
	if receipt.Status != "unknown_harness" {
		t.Fatalf("status=%q", receipt.Status)
	}
	if !strings.Contains(receipt.Error, "mindfs") {
		t.Fatalf("unknown harness error should list supported adapters: %s", receipt.Error)
	}
	if len(runner.preflights) != 0 || len(runner.runs) != 0 {
		t.Fatalf("runner reached before harness lookup: preflights=%d runs=%d", len(runner.preflights), len(runner.runs))
	}
}

func TestEmptyRegistryFailsClosed(t *testing.T) {
	code, receipt, _ := runForTest(t, []string{"mindfs", "haiku", "hello"}, "", AdapterOptions{}, nil)
	if code != ExitPreflightFailed {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitPreflightFailed, receipt)
	}
	if receipt.Status != "preflight_failed" || !strings.Contains(receipt.Error, "dispatch engine") {
		t.Fatalf("unexpected fail-closed receipt: %+v", receipt)
	}
}

func TestModelOutsideManifestIsRejectedBeforeRunner(t *testing.T) {
	runner := okTurnRunner()
	code, receipt, _ := runForTest(t, []string{"mindfs", "definitely-not-a-model", "hello"}, "", AdapterOptions{}, turnRegistry(runner))
	if code != ExitUnsupportedModel {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitUnsupportedModel, receipt)
	}
	if receipt.Status != "unsupported_model" {
		t.Fatalf("status=%q", receipt.Status)
	}
	if len(runner.preflights) != 0 {
		t.Fatal("manifest rejection must run before preflight")
	}
}

type timeoutRunner struct{}

func (timeoutRunner) PreflightTurn(context.Context, TurnRequest) (PreflightInfo, error) {
	return PreflightInfo{Agent: "claude"}, nil
}

func (timeoutRunner) RunTurn(ctx context.Context, _ TurnRequest) (TurnResult, error) {
	<-ctx.Done()
	return TurnResult{}, NewTurnError(ExitDispatchFailed, "dispatch_timeout", "turn exceeded the dispatch timeout")
}

func TestTurnTimeoutIsEnforced(t *testing.T) {
	started := time.Now()
	code, receipt, _ := runForTest(t, []string{"claude", "sonnet", "hello", "--timeout=1s"}, "",
		AdapterOptions{}, map[string]Adapter{"claude": &TurnAdapter{Harness: "claude", Runner: timeoutRunner{}}})
	if code != ExitDispatchFailed {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitDispatchFailed, receipt)
	}
	if receipt.Status != "dispatch_timeout" {
		t.Fatalf("status=%q", receipt.Status)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("timeout not enforced: elapsed=%v", elapsed)
	}
}

func TestStdinPromptAndReceiptFile(t *testing.T) {
	dir := t.TempDir()
	receiptPath := filepath.Join(dir, "nested", "receipt.json")
	runner := okTurnRunner()
	code, receipt, _ := runForTest(t, []string{"mindfs", "haiku", "-", "--receipt", receiptPath}, "from stdin", AdapterOptions{}, turnRegistry(runner))
	if code != ExitOK {
		t.Fatalf("code=%d; receipt=%+v", code, receipt)
	}
	if len(runner.runs) != 1 || runner.runs[0].Prompt != "from stdin" {
		t.Fatalf("runner prompt = %+v", runner.runs)
	}
	sum := sha256.Sum256([]byte("from stdin"))
	if receipt.PromptSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("prompt sha=%q", receipt.PromptSHA256)
	}
	data, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatalf("read receipt: %v", err)
	}
	var onDisk Receipt
	if err := json.Unmarshal(data, &onDisk); err != nil {
		t.Fatalf("decode receipt file: %v", err)
	}
	if onDisk.RequestedModel != "haiku" || onDisk.PromptSHA256 != receipt.PromptSHA256 {
		t.Fatalf("receipt file=%+v", onDisk)
	}
}

func TestParseDashPromptAfterDoubleDash(t *testing.T) {
	inv, err := Parse([]string{"claude", "haiku", "--", "-literal"}, nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if inv.Prompt != "-literal" {
		t.Fatalf("prompt=%q", inv.Prompt)
	}
}

func TestClaudeFamilyMatchAcceptsCanonicalFullID(t *testing.T) {
	matched, reason := ModelsMatch("claude", "claude", "sonnet", "claude-sonnet-5")
	if !matched || reason != "family_match" {
		t.Fatalf("matched=%v reason=%q", matched, reason)
	}
	matched, reason = ModelsMatch("claude", "claude", "haiku", "Qwen4-35B-A3B")
	if matched || reason == "family_match" {
		t.Fatalf("matched=%v reason=%q", matched, reason)
	}
}

func TestTimeoutBoundsAreEnforced(t *testing.T) {
	args := func(v string) []string {
		return []string{"claude", "haiku", "hello", "--timeout", v}
	}
	for _, v := range []string{"1s", "120", "6h", "2m"} {
		inv, err := Parse(args(v), strings.NewReader(""))
		if err != nil {
			t.Fatalf("timeout %q rejected: %v", v, err)
		}
		if inv.Timeout <= 0 {
			t.Fatalf("timeout %q parsed as %v", v, inv.Timeout)
		}
	}
	for _, v := range []string{"", "999ms", "0s", "6h1s", "-1s", "abc"} {
		if _, err := Parse(args(v), strings.NewReader("")); err == nil {
			t.Fatalf("timeout %q must be rejected", v)
		} else if CodeOf(err) != ExitUsage {
			t.Fatalf("timeout %q exit=%d want %d", v, CodeOf(err), ExitUsage)
		}
	}
}

func TestReceiptFieldsCoverTheContract(t *testing.T) {
	runner := okTurnRunner()
	code, receipt, stderr := runForTest(t, []string{"mindfs", "haiku", "hello"}, "", AdapterOptions{}, turnRegistry(runner))
	if code != ExitOK {
		t.Fatalf("exit=%d stderr=%s", code, stderr)
	}
	if receipt.AdapterVersion != "v-fake" {
		t.Fatalf("adapter_version=%q", receipt.AdapterVersion)
	}
	if receipt.UnderlyingAgent != "claude" {
		t.Fatalf("underlying_agent=%q", receipt.UnderlyingAgent)
	}
	if receipt.DispatchInvocation != "turn://mindfs/sess-1" {
		t.Fatalf("dispatch_invocation=%q", receipt.DispatchInvocation)
	}
	required := map[string]string{
		"harness":               receipt.Harness,
		"requested_model":       receipt.RequestedModel,
		"requested_model_input": receipt.RequestedModelInput,
		"selected_model":        receipt.SelectedModel,
		"selected_model_source": receipt.SelectedModelSource,
		"reported_model":        receipt.ReportedModel,
		"reported_model_source": receipt.ReportedModelSource,
		"child_session_id":      receipt.ChildSessionID,
		"underlying_agent":      receipt.UnderlyingAgent,
		"adapter_version":       receipt.AdapterVersion,
		"catalog_probe":         receipt.CatalogProbe,
		"credentials_source":    receipt.CredentialsSource,
		"dispatch_invocation":   receipt.DispatchInvocation,
		"started_at":            receipt.StartedAt,
		"ended_at":              receipt.EndedAt,
		"prompt_sha256":         receipt.PromptSHA256,
		"status":                receipt.Status,
	}
	for name, value := range required {
		if strings.TrimSpace(value) == "" {
			t.Errorf("receipt.%s is empty; receipt=%+v", name, receipt)
		}
	}
	if len(receipt.CapabilitiesProbe) == 0 {
		t.Errorf("capabilities_probe is empty; receipt=%+v", receipt)
	}
	if receipt.ExitCode != ExitOK || receipt.Status != "ok" {
		t.Fatalf("exit=%d status=%q", receipt.ExitCode, receipt.Status)
	}
	if receipt.ReplyText != "OK" {
		t.Fatalf("reply_text=%q", receipt.ReplyText)
	}
}

func TestCanonicalAliasMapsShortNamesOnly(t *testing.T) {
	cases := map[string]string{
		"fable": "fable", "of": "fable",
		"opus": "opus", "op": "opus",
		"sonnet": "sonnet", "os": "sonnet",
		"haiku": "haiku", "ok": "haiku",
		"Sonnet":          "sonnet",
		" sonnet ":        "sonnet",
		"claude-opus-5-5": "claude-opus-5-5",
		"gpt-6.2-sol":     "gpt-6.2-sol",
	}
	for in, want := range cases {
		if got := CanonicalAlias(in); got != want {
			t.Errorf("CanonicalAlias(%q)=%q want %q", in, got, want)
		}
	}
}

func TestIsModelAliasCoversFamilyNamesOnly(t *testing.T) {
	for _, name := range []string{"fable", "of", "opus", "op", "sonnet", "os", "haiku", "ok", " Sonnet "} {
		if !IsModelAlias(name) {
			t.Errorf("IsModelAlias(%q)=false", name)
		}
	}
	for _, name := range []string{"", "default", "claude-sonnet-5", "gpt-6.2-sol"} {
		if IsModelAlias(name) {
			t.Errorf("IsModelAlias(%q)=true", name)
		}
	}
}
