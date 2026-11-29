package nodes

import (
	"testing"
)

func TestSetRelayPersistsRole(t *testing.T) {
	store, err := NewStoreAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := store.SetRelay("worker-01", "worker-relay", "https://ctrl/relay/worker-relay", "worker")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Role != "worker" {
		t.Fatalf("role = %q", rec.Role)
	}

	// 旧调用（只有 edge）不能把已有角色擦掉，也不能给老节点硬塞一个角色。
	if _, err := store.SetRelay("worker-01", "worker-relay", "https://ctrl/relay/worker-relay"); err != nil {
		t.Fatal(err)
	}
	got := store.List()
	if len(got) != 1 || got[0].Role != "worker" {
		t.Fatalf("nodes = %+v", got)
	}
	if _, err := store.SetRelay("legacy-pc", "legacy-pc", "https://ctrl/relay/legacy-pc"); err != nil {
		t.Fatal(err)
	}
	for _, n := range store.List() {
		if n.InstanceID == "legacy-pc" && n.Role != "" {
			t.Fatalf("legacy node got role %q", n.Role)
		}
	}
}
