package kanban

import (
	"errors"
	"testing"
)

func TestLCProjectDialogResultBinding(t *testing.T) {
	f := newLCConsumeFixture(t, "proj_result_identity", false)
	ctx := t.Context()
	msg := f.post(t, lcDeltaUser("请核对绑定", "one", "rr", "main"))
	if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
		t.Fatal(err)
	}
	binding, ok, err := f.svc.ResolveProjectContext(ctx, f.root, msg.ProjectID, msg.ContextKey)
	if err != nil || !ok {
		t.Fatalf("binding: %t %v", ok, err)
	}
	for _, tc := range []string{"owner", "instance", "node", "task", "ref"} {
		t.Run(tc, func(t *testing.T) {
			target := binding
			switch tc {
			case "owner":
				target.OwnerID = "owner-other"
			case "instance":
				target.RootInstance = "other"
			case "node":
				target.NodeID = "other"
			case "task":
				target.TaskID = "another-task"
			case "ref":
				target.Ref.Revision++
			}
			got, err := f.svc.ProjectDialogResult(ctx, target, msg.ID)
			if !errors.Is(err, ErrProjectDialogResultTargetMismatch) || got.Body != "" || got.ReplyID != "" {
				t.Fatalf("target mismatch: got answer=%v err=%v", got.Body != "", err)
			}
		})
	}
}
