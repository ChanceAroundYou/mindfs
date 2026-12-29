package main

import (
	"net/http"
	"strings"
	"testing"
)

// G-YP：任务创建与 Web 面板共用可执行工作流引用。CLI 的 --workflow 既接受
// empty|specified|disabled 枚举、<id>:draft-rN / <id>:vN 显式引用，也接受裸 id；
// 裸 id 由后端解析为最新发布版本，无发布版本时回落到本地草稿。

type workflowSelectionCase struct {
	name        string
	workflow    string
	versionID   string
	wantChoice  string
	wantVersion string
	wantErr     bool
}

func runWorkflowSelectionCases(t *testing.T, cases []workflowSelectionCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			choice, versionID, err := normalizeWorkflowSelection(tc.workflow, tc.versionID)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("normalizeWorkflowSelection(%q, %q) err=nil, want error", tc.workflow, tc.versionID)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeWorkflowSelection(%q, %q) err=%v", tc.workflow, tc.versionID, err)
			}
			if choice != tc.wantChoice || versionID != tc.wantVersion {
				t.Fatalf("normalizeWorkflowSelection(%q, %q) = (%q, %q), want (%q, %q)",
					tc.workflow, tc.versionID, choice, versionID, tc.wantChoice, tc.wantVersion)
			}
		})
	}
}

func TestNormalizeWorkflowSelectionAcceptsBareWorkflowID(t *testing.T) {
	runWorkflowSelectionCases(t, []workflowSelectionCase{
		{name: "bare id", workflow: "temp-workflow", wantChoice: "specified", wantVersion: "temp-workflow"},
		{name: "bare id trimmed", workflow: "  temp-workflow  ", wantChoice: "specified", wantVersion: "temp-workflow"},
		{name: "bare id with underscores", workflow: "wf_2026_12", wantChoice: "specified", wantVersion: "wf_2026_12"},
		{
			name: "bare id with explicit version wins", workflow: "temp-workflow",
			versionID: "temp-workflow:v3", wantChoice: "specified", wantVersion: "temp-workflow:v3",
		},
		{
			name: "bare id with explicit draft wins", workflow: "temp-workflow",
			versionID: "temp-workflow:draft-r2", wantChoice: "specified", wantVersion: "temp-workflow:draft-r2",
		},
		{
			name: "bare id with unrelated explicit version wins", workflow: "temp-workflow",
			versionID: "other-workflow:v1", wantChoice: "specified", wantVersion: "other-workflow:v1",
		},
		{
			name: "explicit version trimmed", workflow: "temp-workflow",
			versionID: "  temp-workflow:v4  ", wantChoice: "specified", wantVersion: "temp-workflow:v4",
		},
	})
}

func TestNormalizeWorkflowSelectionKeepsExplicitReferences(t *testing.T) {
	runWorkflowSelectionCases(t, []workflowSelectionCase{
		{name: "no workflow", wantChoice: "", wantVersion: ""},
		{name: "empty keyword", workflow: "empty", wantChoice: "empty", wantVersion: ""},
		{name: "empty keyword trimmed", workflow: " ", wantChoice: "", wantVersion: ""},
		{name: "disabled keyword", workflow: "disabled", wantChoice: "disabled", wantVersion: ""},
		{
			name: "disabled keyword with version keeps existing behavior", workflow: "disabled",
			versionID: "w:v1", wantChoice: "disabled", wantVersion: "w:v1",
		},
		{
			name: "empty keyword with version keeps existing behavior", workflow: "empty",
			versionID: "w:v1", wantChoice: "empty", wantVersion: "w:v1",
		},
		{
			name: "version flag only implies specified", versionID: "temp-workflow:v1",
			wantChoice: "specified", wantVersion: "temp-workflow:v1",
		},
		{
			name: "version flag only with bare id", versionID: "temp-workflow",
			wantChoice: "specified", wantVersion: "temp-workflow",
		},
		{name: "specified without version", workflow: "specified", wantChoice: "specified", wantVersion: ""},
		{
			name: "specified with version", workflow: "specified", versionID: "w:v2",
			wantChoice: "specified", wantVersion: "w:v2",
		},
		{name: "explicit draft reference", workflow: "temp-workflow:draft-r1", wantChoice: "specified", wantVersion: "temp-workflow:draft-r1"},
		{name: "explicit published reference", workflow: "temp-workflow:v7", wantChoice: "specified", wantVersion: "temp-workflow:v7"},
		{
			name: "explicit reference repeated in version flag", workflow: "temp-workflow:v7",
			versionID: "temp-workflow:v7", wantChoice: "specified", wantVersion: "temp-workflow:v7",
		},
		{
			name: "explicit reference conflicts with version flag", workflow: "temp-workflow:v7",
			versionID: "temp-workflow:v8", wantErr: true,
		},
	})
}

func TestCLITaskCreateWorkflowBareIDPostsSpecified(t *testing.T) {
	created := `{"task":{"id":"task_1"},"activity":{"id":"act_1"}}`
	createArgs := func(extra ...string) []string {
		return append([]string{"create", "fix", "the", "bug", "--root", "mindfs"}, extra...)
	}

	cases := []struct {
		name        string
		args        []string
		wantChoice  string
		wantVersion string
	}{
		{
			name: "bare id via --workflow", args: createArgs("--workflow", "temp-workflow"),
			wantChoice: "specified", wantVersion: "temp-workflow",
		},
		{
			name: "bare id via --workflow-choice", args: createArgs("--workflow-choice", "temp-workflow"),
			wantChoice: "specified", wantVersion: "temp-workflow",
		},
		{
			name: "bare id with explicit draft version", args: createArgs("--workflow", "temp-workflow", "--workflow-version-id", "temp-workflow:draft-r3"),
			wantChoice: "specified", wantVersion: "temp-workflow:draft-r3",
		},
		{
			name: "disabled stays disabled", args: createArgs("--workflow", "disabled"),
			wantChoice: "disabled", wantVersion: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits []kanbanHit
			client := newSessionTestClient(t, recordKanbanHits(&hits, http.StatusOK, created), "")
			var stdout, stderr strings.Builder
			if code := agentCLITask(tc.args, client, &stdout, &stderr); code != exitOK {
				t.Fatalf("create exit=%d stderr=%q", code, stderr.String())
			}
			if len(hits) != 1 || hits[0].method != http.MethodPost || hits[0].path != "/local/api/agent/tasks" {
				t.Fatalf("hits=%v", hits)
			}
			if hits[0].body["input"] != "fix the bug" {
				t.Fatalf("input=%v", hits[0].body["input"])
			}
			if hits[0].body["workflow_choice"] != tc.wantChoice {
				t.Fatalf("workflow_choice=%v want %q", hits[0].body["workflow_choice"], tc.wantChoice)
			}
			if tc.wantVersion == "" {
				if _, ok := hits[0].body["workflow_version_id"]; ok {
					t.Fatalf("workflow_version_id=%v want absent", hits[0].body["workflow_version_id"])
				}
				return
			}
			if hits[0].body["workflow_version_id"] != tc.wantVersion {
				t.Fatalf("workflow_version_id=%v want %q", hits[0].body["workflow_version_id"], tc.wantVersion)
			}
		})
	}
}

func TestCLITaskCreateWorkflowConflictIsUsageError(t *testing.T) {
	hit := false
	h := func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.WriteHeader(http.StatusOK)
	}
	var stdout, stderr strings.Builder
	client := newSessionTestClient(t, h, "")
	code := agentCLITask([]string{
		"create", "fix", "the", "bug", "--root", "mindfs",
		"--workflow", "temp-workflow:v7", "--workflow-version-id", "temp-workflow:v8",
	}, client, &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("conflicting refs exit=%d want %d (stderr=%q)", code, exitUsage, stderr.String())
	}
	if hit {
		t.Fatal("conflicting refs must fail before calling the gateway")
	}
}

func TestCLIOrdinaryTaskSelection(t *testing.T) {
	var hits []kanbanHit
	client := newSessionTestClient(t, recordKanbanHits(&hits, http.StatusOK, `{"task":{"id":"task_1"},"dispatch_error":"unavailable"}`), "")
	var stdout, stderr strings.Builder
	args := []string{"create", "investigate", "--agent", "codex", "--model", "test-terra", "--effort", "high", "--defer"}
	if code := agentCLITask(args, client, &stdout, &stderr); code != exitOK || len(hits) != 1 || !strings.Contains(stderr.String(), "unavailable") {
		t.Fatalf("exit=%d requests=%v stderr=%s", code, hits, stderr.String())
	}
	for key, want := range map[string]any{"agent": "codex", "model": "test-terra", "effort": "high", "start_immediately": false} {
		if hits[0].body[key] != want {
			t.Fatalf("missing selection %s in %v", key, hits[0].body)
		}
	}
}
