package kanban

import (
	"context"
	"errors"
	"testing"

	projectref "mindfs/server/internal/controlsync/projectref"
)

func newProjectSessionReviewTestService(t *testing.T) (*Service, string, projectref.ProjectRef, ProjectContext) {
	t.Helper()
	svc, _, rootID := newLCService(t, nil)
	ref := lcRef(rootID, "project-1", "ri-project-review")
	main, err := svc.EnsureProjectContext(context.Background(), EnsureProjectContextInput{
		RootID: rootID, Ref: ref, ContextKey: ProjectMainContextKey,
	})
	if err != nil {
		t.Fatalf("ensure project main context: %v", err)
	}
	return svc, rootID, ref, main
}

func TestProjectSessionReviewRegisterAndReplyIsIdempotent(t *testing.T) {
	ctx := context.Background()
	svc, rootID, ref, main := newProjectSessionReviewTestService(t)
	request := ProjectSessionReviewRequest{
		RequestID: "psr:test-1", AccountID: "account-1", NodeID: ref.NodeID, RootID: rootID,
		ProjectID: ref.ProjectID, SessionKey: "session-1", Input: "Please review the changed files.",
	}
	first, created, err := svc.RegisterProjectSessionReview(ctx, request)
	if err != nil || !created || first.RequestID != request.RequestID {
		t.Fatalf("register first: row=%+v created=%v err=%v", first, created, err)
	}
	replay, created, err := svc.RegisterProjectSessionReview(ctx, request)
	if err != nil || created || replay.InputHash != first.InputHash {
		t.Fatalf("register replay: row=%+v created=%v err=%v", replay, created, err)
	}
	request.Input = "changed text"
	if _, _, err := svc.RegisterProjectSessionReview(ctx, request); !errors.Is(err, ErrProjectSessionReviewConflict) {
		t.Fatalf("changed request text error = %v, want conflict", err)
	}

	reply := ProjectSessionReviewReply{RequestID: request.RequestID, AccountID: "account-1", NodeID: ref.NodeID, SessionKey: "session-1", Body: "review"}
	if _, _, err := svc.RecordProjectSessionReviewReply(ctx, rootID, reply); !errors.Is(err, ErrProjectSessionReviewNotDispatched) {
		t.Fatalf("undispatched reply error = %v, want not-dispatched", err)
	}
	if _, err := svc.SettleProjectSessionReviewDelivery(ctx, rootID, request.RequestID, "delivered", ""); err != nil {
		t.Fatal(err)
	}
	wrong := reply
	wrong.SessionKey = "other-session"
	if _, _, err := svc.RecordProjectSessionReviewReply(ctx, rootID, wrong); !errors.Is(err, ErrProjectSessionReviewOriginMismatch) {
		t.Fatalf("wrong-origin error = %v, want origin mismatch", err)
	}

	msg, queued, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
		RootID: rootID, Ref: ref, ContextKey: ProjectMainContextKey, OwnerID: main.OwnerID,
		ClientMessageID: request.RequestID, Origin: ProjectDialogOriginUser,
		Source: projectSessionReviewSource, Timeline: projectSessionReviewTimeline,
		Body: projectSessionReviewEnvelope(first, reply.Body),
	})
	if err != nil || !queued || msg.ID == "" {
		t.Fatalf("post sourced review message: msg=%+v queued=%v err=%v", msg, queued, err)
	}
	got, err := svc.ProjectDialogMessages(ctx, rootID, ref.ProjectID, ProjectMainContextKey)
	if err != nil || len(got) != 1 || got[0].Source != projectSessionReviewSource || got[0].Timeline != projectSessionReviewTimeline ||
		got[0].ClientMessageID != request.RequestID || got[0].Body != projectSessionReviewEnvelope(first, reply.Body) {
		t.Fatalf("sourced dialog message=%+v err=%v", got, err)
	}
	duplicate, queued, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
		RootID: rootID, Ref: ref, ContextKey: ProjectMainContextKey, OwnerID: main.OwnerID,
		ClientMessageID: request.RequestID, Origin: ProjectDialogOriginUser,
		Source: projectSessionReviewSource, Timeline: projectSessionReviewTimeline,
		Body: projectSessionReviewEnvelope(first, reply.Body),
	})
	if err != nil || queued || duplicate.ID != msg.ID {
		t.Fatalf("duplicate sourced message: msg=%+v queued=%v err=%v", duplicate, queued, err)
	}
	row, created, err := svc.RecordProjectSessionReviewReply(ctx, rootID, reply)
	if err != nil || created || row.RepliedAt == "" || row.WakeMessageID != msg.ID {
		t.Fatalf("record reply after idempotent post: row=%+v created=%v err=%v", row, created, err)
	}
	if _, created, err := svc.RecordProjectSessionReviewReply(ctx, rootID, reply); err != nil || created {
		t.Fatalf("reply replay created=%v err=%v", created, err)
	}
	status, err := svc.ProjectSessionReviewStatus(ctx, rootID, request.RequestID)
	if err != nil || status.State != "replied" || !status.ReplyReceived || status.Execution != "unknown" {
		t.Fatalf("status=%+v err=%v", status, err)
	}
}

func TestProjectSessionReviewRejectsConflictingReplyAndTracksUnknown(t *testing.T) {
	ctx := context.Background()
	svc, rootID, ref, _ := newProjectSessionReviewTestService(t)
	request := ProjectSessionReviewRequest{RequestID: "psr:test-2", AccountID: "account-1", NodeID: ref.NodeID, RootID: rootID,
		ProjectID: ref.ProjectID, SessionKey: "session-1", Input: "review this"}
	if _, _, err := svc.RegisterProjectSessionReview(ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SettleProjectSessionReviewDelivery(ctx, rootID, request.RequestID, "unknown", "uncertain"); err != nil {
		t.Fatal(err)
	}
	status, err := svc.ProjectSessionReviewStatus(ctx, rootID, request.RequestID)
	if err != nil || status.State != "delivery_unknown" || status.Execution != "unknown" {
		t.Fatalf("unknown status=%+v err=%v", status, err)
	}
	if _, _, err := svc.RecordProjectSessionReviewReply(ctx, rootID, ProjectSessionReviewReply{
		RequestID: request.RequestID, AccountID: "account-1", NodeID: ref.NodeID, SessionKey: "session-1", Body: "review",
	}); err != nil {
		t.Fatalf("reply for unknown delivery: %v", err)
	}
	status, err = svc.ProjectSessionReviewStatus(ctx, rootID, request.RequestID)
	if err != nil || status.State != "replied" || !status.ReplyReceived {
		t.Fatalf("reply-after-unknown status=%+v err=%v", status, err)
	}
	if _, _, err := svc.RecordProjectSessionReviewReply(ctx, rootID, ProjectSessionReviewReply{
		RequestID: request.RequestID, AccountID: "account-1", NodeID: ref.NodeID, SessionKey: "session-1", Body: "different reply",
	}); !errors.Is(err, ErrProjectSessionReviewConflict) {
		t.Fatalf("conflicting reply error = %v, want conflict", err)
	}
}
