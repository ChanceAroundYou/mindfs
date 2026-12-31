package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/fold/anthropic"
	"mindfs/server/internal/agent/types"
)

type archiveTestAgent struct{ RouterAgent }

func (archiveTestAgent) ProjectCompactEnabled(agent string) bool { return agent == "claude" }

func TestProjectDialogCompactBoundRead(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_archive", nil)
	f.svc.SetRouterAgent(archiveTestAgent{f.agent})
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	cap := lcVerifiedReadCap()
	cap.Adapter = "claude"
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: cap})
	msg, _, err := f.svc.PostProjectDialogMessage(t.Context(), ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: "archive", Body: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	var reader RouterToolSpec
	var args []byte
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		turn, _ := ProjectContextTurnFromContext(ctx)
		for _, spec := range req.Tools {
			if spec.Name == types.ProjectArchiveReader {
				reader = spec
			}
		}
		if reader.Handler == nil || reader.Class != RouterToolRead || turn.ProjectArchive() == nil {
			t.Fatal("read capability missing")
		}
		a := turn.ProjectArchive()
		text := strings.Repeat("[2026-12-23T10:00:00Z] 任务 started id=0xdeadbeefcafebabe\n", 165)
		name := types.RouterToolPrefix + "router_read_log"
		a.Record(name, text)
		body, _ := json.Marshal(map[string]any{"model": "claude-sonnet-4-5", "messages": []any{
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "u", "name": name, "input": map[string]any{}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "u", "content": text}}},
		}})
		engine := fold.NewEngine(fold.Config{Mode: "on"}.Normalized(), anthropic.New(), fold.NewArchiveStore(t.TempDir(), time.Hour, 1<<20), nil).ForTurn(a)
		out, err := engine.Fold(fold.Request{Body: body, FoldAllowed: true, Session: &fold.Session{Commits: fold.NewCommits()}})
		id := regexp.MustCompile("archive_id=([A-Za-z0-9]+)").FindSubmatch(out.Body)
		if err != nil || len(id) != 2 {
			t.Fatalf("fold failed: %+v %v", out.Verdict, err)
		}
		args = []byte(`{"archive_id":"` + string(id[1]) + `","offset":23,"max_bytes":8}`)
		got, err := reader.Handler(ctx, args)
		var page struct {
			Content string
			Next    int `json:"next_offset"`
		}
		if err != nil || json.Unmarshal([]byte(got), &page) != nil || page.Next <= 23 || page.Content != text[23:page.Next] {
			t.Fatalf("bad range: %s %v", got, err)
		}
		for _, invalid := range []string{`{"archive_id":"../file"}`, `{"archive_id":"` + string(id[1]) + `","path":"file"}`, `{"archive_id":"` + string(id[1]) + `","offset":-1}`} {
			if _, err := reader.Handler(ctx, []byte(invalid)); err == nil {
				t.Fatal("accepted invalid selector")
			}
		}
		if _, err := reader.Handler(WithProjectContextTurn(ctx, &ProjectContextTurn{ProjectID: "other"}), args); !errors.Is(err, ErrProjectContextTurnInactive) {
			t.Fatalf("wrong project: %v", err)
		}
		f.svc.SetProjectDialogReadGrant(nil)
		if _, err := reader.Handler(ctx, args); err == nil {
			t.Fatal("revoked grant")
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
	}
	result, err := f.svc.RunProjectDialogTurn(t.Context(), msg, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Handler(WithProjectContextTurn(t.Context(), result.Turn), args); !errors.Is(err, ErrProjectContextTurnInactive) {
		t.Fatalf("stale turn: %v", err)
	}
	if result.Turn.ProjectArchive().Ready() {
		t.Fatal("retained archive")
	}
}
