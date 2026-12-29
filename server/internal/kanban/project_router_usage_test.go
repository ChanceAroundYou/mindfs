package kanban

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Compare input projections at the fake agent boundary. No provider is involved.
type projectUsageSample struct {
	Prompt string
	Reads  []string
}

func TestProjectRouterUsage(t *testing.T) {
	modes := []string{"full", "delta", "ref", "shared"}
	results := map[string][]projectUsageSample{}
	for _, mode := range modes {
		results[mode] = replayProjectUsage(t, mode)
	}
	for i, base := range results["delta"] {
		full, ref := results["full"][i], results["ref"][i]
		if !slices.Equal(base.Reads, full.Reads) || len(base.Reads) != 1 {
			t.Fatalf("event %d: acceptance reads changed", i)
		}
		if full.Prompt == base.Prompt {
			t.Fatalf("event %d: event unexpectedly replays full history", i)
		}
		shared := results["shared"][i]
		wantPrompt := base.Prompt
		if i == 1 {
			wantPrompt = ref.Prompt
		}
		if shared.Prompt != wantPrompt || !slices.Equal(shared.Reads, base.Reads) {
			t.Fatalf("event %d: shared read changed the wrong payload", i)
		}
		hit := i == 1 || i == 4
		wantReads := 1
		if i == 4 {
			wantReads++
		}
		if (ref.Prompt != base.Prompt) != hit || len(ref.Reads) != wantReads ||
			base.Reads[0] != ref.Reads[0] {
			t.Fatalf("event %d: unexpected reference or extra read", i)
		}
	}
	for _, mode := range modes {
		var prompts, tools, returns int
		for i, sample := range results[mode] {
			prompts += len(sample.Prompt)
			tools += len(sample.Reads)
			for _, body := range sample.Reads {
				returns += len(body)
			}
			if os.Getenv("MINDFS_USAGE_303") == "1" {
				raw, err := json.Marshal(sample)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("usage303 %s %d %s", mode, i, raw)
			}
		}
		t.Logf("%s turns=%d tools=%d prompt_bytes=%d result_bytes=%d total=%d",
			mode, len(results[mode]), tools, prompts, returns, prompts+returns)
	}
}

func replayProjectUsage(t *testing.T, mode string) []projectUsageSample {
	t.Helper()
	ctx := t.Context()
	f := newLCTaskEventFixture(t, "usage303")
	b := f.ensureBinding(t, f.ref)
	store := f.store(t)
	root, err := f.svc.Roots.GetRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{
		ActorID: "owner-1", ProjectID: b.ProjectID, RootInstance: b.RootInstance,
		RootPath: root.RootPath, Capability: lcVerifiedReadCap(),
	})
	// Interrupted after consume, before answering. It must stay pending across wakes.
	const question = "只读核对验收记录，禁止写入或部署。版本是否一致？"
	user := f.postUser(t, "question", question)
	preview, _, err := f.svc.ProjectDialogTurnPrompt(ctx, user)
	if err != nil || preview.RawInput != question {
		t.Fatalf("input: %+v %v", preview, err)
	}
	id := projectDialogInboxRequestID(user.ID)
	if err := f.svc.consumeProjectDialogReceipt(ctx, b, user, id, id); err != nil {
		t.Fatal(err)
	}

	var samples []projectUsageSample
	var events []ProjectDialogMessage
	seen := map[[2]string]string{}
	ids := []string{user.ID, "pmsg_0000000000000000"}
	interrupted := errors.New("fixture: lost result")
	for i, key := range []string{"A1", "A1", "B1", "A2", "A2", "B2", "B2", "B2"} {
		// 5 loses the result, 6 follows the failure, 7 follows an explicit close.
		if i == 7 {
			f.rs.closeProjectContextSession(ctx, b.ProjectID, b.ContextKey, "fixture")
		}
		task := key[:1]
		summary := strings.Repeat("核对记录通过，保留原文。", 41) + "证据版本号为v" + key[1:]
		event := TaskWakeEvent{TaskID: "task_" + task, RunID: "run_" + task, EventID: fmt.Sprintf("evt%d", i),
			Reason: "worker_message", Summary: summary}
		batch := lcTaskEventBatch(f.root, "wake-"+event.EventID, event)
		msg, created, err := f.postEvent(t, ctx, b, batch)
		if err != nil || !created || msg.Source != "task_wake" || msg.Timeline != "task_wake" ||
			!strings.Contains(msg.Body, "task_id="+event.TaskID+" ") ||
			!strings.HasSuffix(msg.Body, "run_id="+event.RunID+" event_id="+event.EventID+" evidence="+summary) {
			t.Fatalf("post %d: %v", i, err)
		}
		next, err := nextProjectDialogMessage(ctx, store, b)
		if err != nil || next.ID != msg.ID {
			t.Fatalf("dispatch %d: %v", i, err)
		}
		env, prompt, err := f.svc.ProjectDialogTurnPrompt(ctx, next)
		if err != nil {
			t.Fatal(err)
		}
		prior, err := f.svc.projectDialogPriorMessages(ctx, store, msg, b.ContextKey, nil)
		if err != nil {
			t.Fatal(err)
		}
		full := BuildProjectDialogPromptEnvelope(msg, b, prior, ProjectDialogPromptOptions{})
		full.BusinessOpening, full.TechnicalRebuild, full.CurrentScene = env.BusinessOpening, env.TechnicalRebuild, env.CurrentScene
		want := append([]ProjectDialogMessage{msg, user}, events...)
		checkUsageBackgrounds(t, full, want)
		// Each fresh event session receives the current event and the still
		// unanswered cross-timeline input, never prior events from the user lane.
		if env.Kind != RouterPromptKindEvent || env.RawInput != "" || len(env.Backgrounds) != 2 {
			t.Fatalf("event %d backgrounds: %+v", i, env.Backgrounds)
		}
		current, pendingBG := env.Backgrounds[0], env.Backgrounds[1]
		if current.Ref != msg.ID || current.Body != msg.Body || pendingBG.Ref != "continuity:"+user.ID || pendingBG.Source != user.Source || pendingBG.Timeline != user.Timeline || !strings.Contains(pendingBG.Body, question) || !strings.Contains(pendingBG.Body, "尚待答复") {
			t.Fatalf("event %d lost current event or pending constraint: %+v", i, env.Backgrounds)
		}
		if env.BusinessOpening == "" || env.TechnicalRebuild == "" {
			t.Fatalf("event %d: opening=%q rebuild=%q", i, env.BusinessOpening, env.TechnicalRebuild)
		}
		events = append(events, msg)
		ids = append(ids, msg.ID, fmt.Sprintf("pmsg_%016d", i+1))
		normalize := strings.NewReplacer(ids...)
		projection := env
		if mode == "full" {
			projection = full
		}
		path := key + ".txt"
		acceptPath := "accept.txt"
		accept := event.TaskID + " " + event.EventID + " verified"
		if i == 1 {
			acceptPath, accept = path, summary
		}
		scope := [2]string{event.TaskID, event.RunID}
		if i >= 6 {
			clear(seen)
		}
		hit := seen[scope] == summary && (mode == "ref" || (mode == "shared" && path == acceptPath))
		if hit {
			projection.Backgrounds = slices.Clone(env.Backgrounds)
			ref := fmt.Sprintf("read %s sha256=%x", path, sha256.Sum256([]byte(summary)))
			projection.Backgrounds[0].Body = strings.Replace(msg.Body, summary, ref, 1)
		}
		if err := os.WriteFile(filepath.Join(root.RootPath, path), []byte(summary), 0600); err != nil {
			t.Fatal(err)
		}
		if acceptPath != path {
			if err := os.WriteFile(filepath.Join(root.RootPath, acceptPath), []byte(accept), 0600); err != nil {
				t.Fatal(err)
			}
		}
		f.agent.fail = nil
		if i == 5 {
			f.agent.fail = interrupted
		}
		f.agent.run = func(ctx context.Context, req RouterAgentRequest) {
			if req.Agent != "claude" || req.Model != "" || req.Effort != "low" {
				t.Fatalf("event %d: fixture selection changed", i)
			}
			turn, ok := ProjectContextTurnFromContext(ctx)
			if !ok {
				t.Fatalf("event %d: missing turn", i)
			}
			if req.Prompt != prompt || req.SessionKey != turn.RuntimeSessionKey() || req.TaskID != "" || req.DeveloperInstructions != projectRouterInstructions() {
				t.Fatalf("event %d: agent boundary drift", i)
			}
			sample := projectUsageSample{Prompt: normalize.Replace(RenderRouterPromptEnvelope(projection))}
			got := sample.read(t, ctx, req, acceptPath)
			if got != accept {
				t.Fatalf("event %d: acceptance mismatch", i)
			}
			if hit {
				if path != acceptPath {
					got = sample.read(t, ctx, req, path)
				}
				marker := fmt.Sprintf("read %s sha256=%x", path, sha256.Sum256([]byte(got)))
				bg := &projection.Backgrounds[0]
				bg.Body = strings.Replace(bg.Body, marker, got, 1)
				if RenderRouterPromptEnvelope(projection) != req.Prompt {
					t.Fatalf("event %d: reference did not restore the exact prompt", i)
				}
			}
			samples = append(samples, sample)
		}
		out, err := f.rs.runBoundDialogTurn(ctx, b, next, 0)
		state, evidence := ProjectInboxProcessed, projectTaskEventEvidence(msg.ID)
		if i == 5 {
			if !errors.Is(err, interrupted) {
				t.Fatalf("interruption: %v", err)
			}
			state, evidence = ProjectInboxConsumed, ""
		} else {
			if err != nil {
				t.Fatal(err)
			}
			if err := confirmProjectTaskEventProcessed(ctx, store, b, msg, out); err != nil {
				t.Fatal(err)
			}
			seen[scope] = summary
		}
		replay, created, err := f.postEvent(t, ctx, b, batch)
		if err != nil || created || replay.ID != msg.ID {
			t.Fatalf("replay %d: %v", i, err)
		}
		if _, err := nextProjectDialogMessage(ctx, store, b); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("requeued %d: %v", i, err)
		}
		r := f.receipt(t, batch.RequestID)
		if r.State != state || r.ProcessEvidence != evidence || r.TurnID != "dialog:"+msg.ID || f.agent.calls.Load() != int64(i+1) {
			t.Fatalf("event %d: receipt %+v calls=%d", i, r, f.agent.calls.Load())
		}
		pending := lcEventPending(t, f.svc, f.root, b.ProjectID)
		if len(pending) != 1 || pending[0].MessageID != user.ID || pending[0].Body != question {
			t.Fatalf("pending: %+v", pending)
		}
		usage := map[string]any{}
		if _, err := projectTurnEvidence(ctx, out.Turn, store, "usage", "", 0, usage); err != nil {
			t.Fatal(err)
		}
		rows := usage["items"].([]projectTurnUsage)
		if len(rows) != i+1 || len(samples) != i+1 || rows[0].Turn != r.TurnID ||
			rows[0].Calls != int64(len(samples[i].Reads)) || rows[0].Input != nil || rows[0].Output != nil ||
			rows[0].Cached != nil || rows[0].Written != nil {
			t.Fatalf("event %d: usage %+v", i, rows)
		}
	}
	return samples
}

func checkUsageBackgrounds(t *testing.T, env RouterPromptEnvelope, want []ProjectDialogMessage) {
	t.Helper()
	if env.Kind != RouterPromptKindEvent || env.RawInput != "" || len(env.Backgrounds) != len(want) {
		t.Fatalf("event %d: backgrounds=%d want=%d", env.Order, len(env.Backgrounds), len(want))
	}
	for j, m := range want {
		bg := env.Backgrounds[j]
		if bg.Ref != m.ID || bg.Source != m.Source || bg.Timeline != m.Timeline || bg.Origin != m.Origin || bg.Order != m.Sequence || bg.Body != m.Body {
			t.Fatalf("event %d: background %d mismatch", env.Order, j)
		}
	}
}

func (s *projectUsageSample) read(t *testing.T, ctx context.Context, req RouterAgentRequest, path string) string {
	t.Helper()
	var read RouterToolSpec
	for _, tool := range req.Tools {
		if tool.Class != RouterToolRead {
			t.Fatalf("unexpected capability %s", tool.Name)
		}
		if tool.Name == "router_read_file" {
			read = tool
		}
	}
	if read.Handler == nil {
		t.Fatal("missing read tool")
	}
	raw, err := read.Handler(ctx, json.RawMessage(fmt.Sprintf(`{"path":%q}`, path)))
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Path, Content       string
		Truncated, Redacted bool
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil || result.Path != path || result.Truncated || result.Redacted {
		t.Fatalf("read %s: %v %s", path, err, raw)
	}
	s.Reads = append(s.Reads, raw)
	return result.Content
}
