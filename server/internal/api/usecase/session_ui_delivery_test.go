package usecase

import (
	"context"
	"encoding/json"
	"mindfs/server/internal/session"
	"testing"
	"time"
)

func TestUIDeliveryIdentityInSessionWindow(t *testing.T) {
	ctx := context.Background()
	svc, m, _, r := newDeliveryService(t)
	defer m.Shutdown()
	s, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "ui"})
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"A", "B", "A"} {
		if err := svc.SendMessage(ctx, SendMessageInput{RootID: r, Key: s.Key, Agent: "claude", Content: "same", DeliveryID: "ui:" + id, UserTimestamp: time.Now().Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := m.Get(ctx, s.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, row := range got.Exchanges {
		if row.Role != "user" {
			continue
		}
		b, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		var data struct {
			RequestID string `json:"request_id"`
		}
		if err = json.Unmarshal(b, &data); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, data.RequestID)
	}
	if len(ids) != 2 || ids[0] != "A" || ids[1] != "B" {
		t.Fatalf("request IDs: %q", ids)
	}
}
