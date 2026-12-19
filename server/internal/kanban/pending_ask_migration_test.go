package kanban

import (
	"testing"

	rootfs "mindfs/server/internal/fs"
)

func TestPendingAskSurvivesTaskStoreReopen(t *testing.T) {
	root := rootfs.NewRootInfo("ask", "ask", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	ask, err := NewPendingAskStore(store.db).CreatePendingAsk(t.Context(), pendingAskNodeQuestionInput())
	if closeErr := store.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := NewPendingAskStore(reopened.db).GetPendingAsk(t.Context(), ask.ID)
	if err != nil || got.Status != PendingAskStatusPending || got.ToolCallID != ask.ToolCallID || got.SessionKey != ask.SessionKey {
		t.Fatalf("lost pending request: %+v, %v", got, err)
	}
}
