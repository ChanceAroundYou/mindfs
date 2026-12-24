package fold

import (
	"strings"
	"testing"
)

func TestClassifyFirstForwardSafeCategories(t *testing.T) {
	largeJSON := `{` + `"rows":[` + strings.Repeat(`{"id":1,"name":"alpha"},`, 40) + `{"id":2,"name":"omega"}]}`
	repeatLog := strings.Join([]string{
		"[2026-12-23T10:00:01Z] worker started id=0xdeadbeefcafebabe",
		"[2026-12-23T10:00:02Z] worker started id=0xdeadbeefcafebabe",
		"[2026-12-23T10:00:03Z] worker started id=0xdeadbeefcafebabe",
		"[2026-12-23T10:00:04Z] worker started id=0xdeadbeefcafebabe",
		"[2026-12-23T10:00:05Z] worker started id=0xdeadbeefcafebabe",
		"[2026-12-23T10:00:06Z] worker started id=0xdeadbeefcafebabe",
	}, "\n")
	repeatListing := strings.Join([]string{
		"/repo/src/a.ts", "/repo/src/a.ts", "/repo/src/a.ts", "/repo/src/a.ts",
		"/repo/src/a.ts", "/repo/src/a.ts", "/repo/src/a.ts", "/repo/src/a.ts",
		"/repo/src/b.ts", "/repo/src/b.ts", "/repo/src/b.ts", "/repo/src/b.ts",
	}, "\n")
	buildOutput := strings.Join([]string{
		"--- PASS: TestAlpha (0.01s)", "--- PASS: TestBeta (0.02s)",
		"--- FAIL: TestGamma (0.03s)", "FAIL", "exit status 1",
	}, "\n")
	repeatedContent := strings.Join([]string{
		firstForwardContentSection("schema validation notes", 80),
		firstForwardContentSection("schema validation notes", 80),
		firstForwardContentSection("schema validation notes", 80),
		firstForwardContentSection("schema validation notes", 80),
	}, "\n\n")
	cases := []struct {
		name         string
		text         string
		user         string
		tool         string
		input        string
		wantSafe     bool
		wantCat      string
		wantPreserve string
	}{
		{name: "large json", text: largeJSON, tool: "Bash", input: `{"command":"cat data.json"}`, wantSafe: true, wantCat: FirstForwardLargeJSON},
		{name: "repeated log", text: repeatLog, tool: "Bash", input: `{"command":"tail app.log"}`, wantSafe: true, wantCat: FirstForwardRepeatedLog},
		{name: "repeated grep", text: repeatListing, tool: "Grep", input: `{"pattern":"alpha","path":"src"}`, wantSafe: true, wantCat: FirstForwardRepeatedListing},
		{name: "build output", text: buildOutput, tool: "Bash", input: `{"command":"go test ./..."}`, wantSafe: true, wantCat: FirstForwardTestBuildOutput},
		{name: "repeated content", text: repeatedContent, tool: "Bash", input: `{"command":"cat notes.txt"}`, wantSafe: true, wantCat: "repeated_content"},
		{name: "middle error kept", text: repeatLog + "\n" + repeatLog + "\n" + repeatLog + "\n" + repeatLog + "\nerror: unique failure in middle\n" + repeatLog + "\n" + repeatLog + "\n" + repeatLog + "\n" + repeatLog, tool: "Bash", input: `{"command":"tail app.log"}`, wantPreserve: FirstForwardPreserveError},
		{name: "source kept", text: "package main\nfunc main() {\n\tprintln(\"hi\")\n}\n", tool: "Read", input: `{"file_path":"/repo/main.go"}`, wantPreserve: FirstForwardPreserveSource},
		{name: "source kept by shape", text: "func A() {}\nfunc B() {}\nfunc C() {}\n", tool: "Bash", input: `{"command":"cat snippet"}`, wantPreserve: FirstForwardPreserveSource},
		{name: "proof kept", text: "Theorem: every group has an identity.\nProof: by induction.\n∎", tool: "Bash", input: `{"command":"cat proof.txt"}`, wantPreserve: FirstForwardPreserveProof},
		{name: "research table kept", text: "1,2.5,3.1\n2,4.5,5.1\n3,6.5,7.1\n4,8.5,9.1\n5,10.5,11.1\n6,12.5,13.1", tool: "Bash", input: `{"command":"cat run.csv"}`, wantPreserve: FirstForwardPreserveResearch},
		{name: "research extension kept", text: strings.Repeat("alpha beta gamma\n", 50), tool: "Read", input: `{"file_path":"/data/sample.fastq"}`, wantPreserve: FirstForwardPreserveResearch},
		{name: "user full english", text: repeatLog, user: "Show me the full output of that command.", tool: "Bash", input: `{"command":"tail app.log"}`, wantPreserve: FirstForwardPreserveUser},
		{name: "user full chinese", text: repeatLog, user: "请保留原文，不要精简这个输出。", tool: "Bash", input: `{"command":"tail app.log"}`, wantPreserve: FirstForwardPreserveUser},
		{name: "unknown stays verbatim", text: "alpha prose one\nbeta prose two\ngamma prose three\ndelta prose four\nepsilon prose five\nzeta prose six\neta prose seven\ntheta prose eight\niota prose nine\nkappa prose ten\nlambda prose eleven\nmu prose twelve", tool: "Bash", input: `{"command":"echo"}`, wantPreserve: FirstForwardPreserveUnknown},
		{name: "already folded stays verbatim", text: PointerMarker + " already compacted", tool: "Bash", input: `{"command":"cat"}`, wantPreserve: FirstForwardPreserveUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyFirstForward(tc.text, tc.user, tc.tool, tc.input)
			if tc.wantSafe {
				if !got.Safe || got.Category != tc.wantCat {
					t.Fatalf("ClassifyFirstForward() = %+v, want safe category %q", got, tc.wantCat)
				}
				return
			}
			if got.Safe {
				t.Fatalf("ClassifyFirstForward() unexpectedly safe: %+v", got)
			}
			if got.Preserve != tc.wantPreserve {
				t.Fatalf("Preserve = %q, want %q", got.Preserve, tc.wantPreserve)
			}
		})
	}
}

func firstForwardContentSection(label string, lines int) string {
	var builder strings.Builder
	for i := 0; i < lines; i++ {
		builder.WriteString(label)
		builder.WriteString(": deterministic paragraph number ")
		builder.WriteString(string(rune('a' + i%26)))
		builder.WriteString(" with stable explanatory text and no volatile fields\n")
	}
	return strings.TrimSuffix(builder.String(), "\n")
}

func TestClassifyFirstForwardToolResultUserTextDoesNotTriggerFullRequest(t *testing.T) {
	text := strings.Join([]string{
		"line one", "line one", "line one", "line one", "line two", "line two", "line two", "line two",
	}, "\n")
	// The adapter only passes user-authored text in userText. Even if the
	// caller mistakenly passed tool output there, classification still only
	// treats explicit request phrasing as a full-content request; ordinary
	// repeated output remains eligible.
	got := ClassifyFirstForward(text, "please explain this log", "Bash", `{"command":"tail app.log"}`)
	if !got.Safe {
		t.Fatalf("ordinary repeated log should be safe: %+v", got)
	}
}

func TestFirstForwardPartialRepetitionPreservesUniqueContent(t *testing.T) {
	section := firstForwardContentSection("report", 80)
	text := strings.Join([]string{section, section, section, "本次唯一结论：样本已排除。", section}, "\n")
	got := ClassifyFirstForward(text, "", "Bash", `{"command":"cat report.txt"}`)
	if got.Safe {
		t.Fatalf("partial repetition cannot justify eliding a unique conclusion: %+v", got)
	}
}
