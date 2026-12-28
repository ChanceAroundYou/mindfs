package fold

import (
	"crypto/rand"
	"errors"
	"sync"
)

// TurnArchive is a capability held by one validated tool binding. It has no
// filesystem or session-key lookup. A resumed transcript alone cannot populate
// it, and the same tool result gets a different opaque ID in every turn.
type TurnArchive struct {
	mu        sync.Mutex
	tool      string
	valid     func() bool
	ids       map[turnResult]string
	originals map[string]string
	published map[string]bool
	bytes     int
	reads     FirstForwardReadStats
}

type turnResult struct{ tool, text string }

func NewTurnArchive(readTool string) *TurnArchive {
	return NewGuardedTurnArchive(readTool, nil)
}

func NewGuardedTurnArchive(readTool string, valid func() bool) *TurnArchive {
	return &TurnArchive{tool: readTool, valid: valid, ids: make(map[turnResult]string), originals: make(map[string]string), published: make(map[string]bool)}
}

// Record is called only after the current turn's own tool succeeded. Bound
// retained text to the Router request limit, leaving excess output verbatim.
func (a *TurnArchive) Record(tool, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ids == nil || tool == "" || tool == a.tool || len(text) == 0 || len(text) > (16<<20)-a.bytes || len(a.ids) >= 4096 {
		return
	}
	key := turnResult{tool, text}
	if _, ok := a.ids[key]; ok {
		return
	}
	id := rand.Text()
	a.ids[key] = id
	a.originals[id] = text
	a.bytes += len(text)
}

func (a *TurnArchive) Reader() string { return a.tool }

func (a *TurnArchive) Ready() bool {
	a.mu.Lock()
	ready := a.tool != "" && len(a.ids) > 0
	a.mu.Unlock()
	return ready
}

func (a *TurnArchive) Read(id string) (string, bool) {
	if a.valid != nil && !a.valid() {
		return "", false
	}
	return a.lookup(id)
}

func (a *TurnArchive) lookup(id string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.published[id] {
		return "", false
	}
	return a.originals[id], true
}

// The next ledger sample includes successful tool reads without persisting
// any archive IDs or contents.
func (a *TurnArchive) NoteRead(id string, offset, limit int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.published[id] {
		a.reads.Add(FirstForwardReadEvent{Archive: id, Source: FirstForwardReadSourceTool, Offset: int64(offset), Limit: int64(limit), OK: true})
	}
}

func (a *TurnArchive) ReadStats() FirstForwardReadStats {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reads.Clone()
}

func (a *TurnArchive) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ids, a.originals, a.published = nil, nil, nil
	a.reads = FirstForwardReadStats{}
}

func (a *TurnArchive) reference(tool, text string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ids[turnResult{tool, text}]
}

// Publish only IDs that survived selection, splicing and pair verification.
func (a *TurnArchive) publish(paths []string, pending []firstForwardPending) bool {
	// Resolve authorization only when a verified rewrite is about to leave.
	// No extra adapter preflight for ordinary, small, or protected requests.
	if a.valid != nil && !a.valid() {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.published == nil {
		return false
	}
	for _, id := range paths {
		a.published[id] = true
	}
	for _, f := range pending {
		a.published[f.entry.Path] = true
	}
	return true
}

// ForTurn uses the normal host policy and wire adapter but shares neither
// pointer literals nor archive storage with ordinary sessions.
func (e *Engine) ForTurn(a *TurnArchive) *Engine {
	local := *e
	local.turn = a
	local.cache = nil
	return &local
}

func (e *Engine) archiveRef(tool, text string, write bool) (string, error) {
	if e.turn != nil {
		if id := e.turn.reference(tool, text); id != "" {
			return id, nil
		}
		return "", errors.New("tool result outside active turn")
	}
	if write {
		return e.archive.Write(text)
	}
	return e.archive.PathFor(text), nil
}

func (e *Engine) pointer(in PointerInput) string {
	if e.turn != nil {
		in.ReadTool = e.turn.tool
	}
	return RenderPointer(in)
}
