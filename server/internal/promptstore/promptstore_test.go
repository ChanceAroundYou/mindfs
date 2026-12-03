package promptstore

import (
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

func TestAppendMovesExistingToLatestAndLimits(t *testing.T) {
	store := &Store{filePath: filepath.Join(t.TempDir(), "prompts.json")}
	for i := 0; i < maxItems; i++ {
		if _, err := store.Append("prompt-" + strconv.Itoa(i)); err != nil {
			t.Fatalf("Append(%d) returned error: %v", i, err)
		}
	}
	items, err := store.Append("prompt-10")
	if err != nil {
		t.Fatalf("Append(existing) returned error: %v", err)
	}
	if len(items) != maxItems {
		t.Fatalf("expected %d prompts after move, got %d", maxItems, len(items))
	}
	if items[len(items)-1] != "prompt-10" {
		t.Fatalf("expected moved prompt at end, got %q", items[len(items)-1])
	}
	items, err = store.Append("prompt-new")
	if err != nil {
		t.Fatalf("Append(new) returned error: %v", err)
	}
	if len(items) != maxItems {
		t.Fatalf("expected %d prompts after limit, got %d", maxItems, len(items))
	}
	for _, item := range items {
		if item == "prompt-0" {
			t.Fatalf("expected oldest prompt to be trimmed, got %#v", items)
		}
	}
	if items[len(items)-1] != "prompt-new" {
		t.Fatalf("expected newest prompt at end, got %q", items[len(items)-1])
	}
}

func TestDeleteRemovesOnlyMatchingPrompt(t *testing.T) {
	store := &Store{filePath: filepath.Join(t.TempDir(), "prompts.json")}
	for _, item := range []string{"first prompt", "second prompt", "third prompt"} {
		if _, err := store.Append(item); err != nil {
			t.Fatalf("Append(%q) returned error: %v", item, err)
		}
	}
	items, err := store.Delete(" second prompt ")
	if err != nil {
		t.Fatalf("Delete returned error: %v", err)
	}
	if want := []string{"first prompt", "third prompt"}; !slices.Equal(items, want) {
		t.Fatalf("Delete items = %#v, want %#v", items, want)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if !slices.Equal(items, loaded) {
		t.Fatalf("persisted items = %#v, want %#v", loaded, items)
	}
}

func TestSetItemRefusesToOverflow(t *testing.T) {
	store := &Store{filePath: filepath.Join(t.TempDir(), "prompts.json")}
	for i := 0; i < maxItems; i++ {
		if err := store.SetItem("prompt-"+strconv.Itoa(i), true); err != nil {
			t.Fatalf("SetItem(%d): %v", i, err)
		}
	}
	if err := store.SetItem("overflow", true); err == nil {
		t.Fatal("SetItem should fail when the store is full")
	}
	if err := store.SetItem("prompt-3", true); err != nil {
		t.Fatalf("SetItem(existing) should be a no-op: %v", err)
	}
	if err := store.SetItem("prompt-3", false); err != nil {
		t.Fatalf("SetItem(remove): %v", err)
	}
	items, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(items) != maxItems-1 {
		t.Fatalf("expected %d items after remove, got %d", maxItems-1, len(items))
	}
}
