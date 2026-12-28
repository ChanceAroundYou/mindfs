package fold

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
)

// FirstForwardLedger is the Phase 3 accounting for one request. It is kept
// separate from FoldedBytes/FoldedBlocks (historical folding) in the ledger row
// so first-forward compaction and historical folding never blur together.
type FirstForwardLedger struct {
	Preview           bool                     `json:"preview,omitempty"`
	Blocks            int                      `json:"blocks"`
	NewBlocks         int                      `json:"new_blocks"`
	ReusedBlocks      int                      `json:"reused_blocks"`
	KeptBlocks        int                      `json:"kept_blocks"`
	OriginalBytes     int                      `json:"original_bytes"`
	FirstForwardBytes int                      `json:"first_forward_bytes"`
	CompactedBytes    int                      `json:"compacted_bytes"`
	ArchiveAttempts   int                      `json:"archive_attempts"`
	ArchiveOK         int                      `json:"archive_ok"`
	ArchiveFailures   int                      `json:"archive_failures"`
	Categories        map[string]int           `json:"categories,omitempty"`
	FallbackReasons   map[string]int           `json:"fallback_reasons,omitempty"`
	ReadBacks         FirstForwardReadStats    `json:"read_backs"`
	ToolReadSignals   []FirstForwardReadSignal `json:"tool_read_signals,omitempty"`
}

type firstForwardPending struct {
	key      PointerCacheKey
	entry    FirstForwardEntry
	restored bool
}

type firstForwardPassResult struct {
	replacements []Replacement
	ledger       *FirstForwardLedger
	pending      []firstForwardPending
	state        *FirstForwardState
	keys         map[PointerCacheKey]struct{}
	toolSignals  map[string]struct{}
}

func (p *firstForwardPassResult) commit() {
	if p == nil || p.state == nil {
		return
	}
	for _, item := range p.pending {
		if item.restored {
			p.state.AdoptRestored(item.key, item.entry)
			continue
		}
		p.state.Commit(item.key, item.entry)
	}
	p.state.DropUnrestored()
}

func newFirstForwardLedger(preview bool) *FirstForwardLedger {
	return &FirstForwardLedger{Preview: preview}
}

func (l *FirstForwardLedger) addCategory(category string) {
	if l.Categories == nil {
		l.Categories = make(map[string]int)
	}
	l.Categories[category]++
}

func (l *FirstForwardLedger) addFallback(reason string) {
	if l.FallbackReasons == nil {
		l.FallbackReasons = make(map[string]int)
	}
	l.FallbackReasons[reason]++
}

func (l *FirstForwardLedger) addApplied(originalBytes, literalBytes int, category string, reused bool) {
	l.Blocks++
	if reused {
		l.ReusedBlocks++
	} else {
		l.NewBlocks++
	}
	l.OriginalBytes += originalBytes
	l.FirstForwardBytes += literalBytes
	if saved := originalBytes - literalBytes; saved > 0 {
		l.CompactedBytes += saved
	}
	if category != "" {
		l.addCategory(category)
	}
}

func (l *FirstForwardLedger) addKept(reason string) {
	l.KeptBlocks++
	l.addFallback(reason)
}

// firstForwardPass compacts deterministic-safe results from the newest closed
// round on their first forward and reuses previously compacted representations
// on every later request. It never touches historical folding policy.
func (e *Engine) firstForwardPass(req Request, conv *Conversation, state *FirstForwardState, preview bool) firstForwardPassResult {
	result := firstForwardPassResult{
		ledger:      newFirstForwardLedger(preview),
		keys:        make(map[PointerCacheKey]struct{}),
		toolSignals: make(map[string]struct{}),
	}
	if !e.cfg.FirstForwardOn() {
		return result
	}
	if state == nil {
		if preview {
			state = NewFirstForwardState(nil)
		} else {
			state = NewFirstForwardState(nil)
			req.Session.FirstForward = state
		}
	}
	result.state = state
	owned := map[string]struct{}{}
	for _, name := range state.ProtectedNames() {
		owned[name] = struct{}{}
	}
	if req.Session != nil && req.Session.Commits != nil {
		for _, name := range req.Session.Commits.ProtectedNames() {
			owned[name] = struct{}{}
		}
	}
	restoring := state.RestoredCount() > 0
	newest := -1
	for index := len(conv.Rounds) - 1; index >= 0; index-- {
		if len(conv.Rounds[index].Results) > 0 {
			newest = index
			break
		}
	}
	for roundIndex, round := range conv.Rounds {
		for _, resultItem := range round.Results {
			if resultItem.NonText || len(resultItem.Parts) == 0 {
				continue
			}
			part := resultItem.Parts[0]
			if len(resultItem.Parts) > 1 {
				part = largestPart(resultItem.Parts)
			}
			variant := ""
			if resultItem.Failed {
				variant = PointerVariantFailed
			}
			key := NewPointerCacheKeyVariant(resultItem.ToolName, resultItem.InputSummary, variant, req.Body[part.Start:part.End])
			// A pointer already rendered into an older round is stable: never
			// re-classify it as a fresh read-back or full request.
			if partLooksFolded(req.Body, part) {
				continue
			}
			// A new read-back tool result (Read/shell/HTTP endpoint) against an
			// archive owned by this session is the explicit full/range request;
			// it takes priority over any old pointer and stays verbatim in the
			// forwarded request.
			if signal, matched := e.archiveReadbackSignal(req, owned, resultItem); matched {
				signalKey := readSignalKey(signal.Archive, signal.Offset, signal.Limit)
				fresh := false
				if preview {
					_, localSeen := result.toolSignals[signalKey]
					fresh = !localSeen && !state.HasToolReadbackSignal(signal)
				} else {
					fresh = state.NoteToolReadbackSignal(signal)
				}
				if fresh {
					result.toolSignals[signalKey] = struct{}{}
					result.ledger.ToolReadSignals = append(result.ledger.ToolReadSignals, signal)
				}
				if !preview {
					state.Keep(key, FirstForwardPreserveReadback)
				}
				result.ledger.addKept(FirstForwardPreserveReadback)
				result.keys[key] = struct{}{}
				continue
			}
			// An explicit user full-content request in the newest round must
			// send the fresh result verbatim instead of reusing an old pointer;
			// older rounds keep their existing pointers unchanged.
			if roundIndex == newest && UserRequestsFullContent(conv.LastUserText) {
				if !preview {
					state.Keep(key, FirstForwardPreserveUser)
				}
				result.ledger.addKept(FirstForwardPreserveUser)
				result.keys[key] = struct{}{}
				continue
			}
			if entry, ok := state.Lookup(key); ok {
				applied, entryOut, reason := e.reuseFirstForwardEntry(req, state, key, resultItem, part, entry, preview, result.ledger)
				if applied {
					result.replacements = append(result.replacements, Replacement{Span: part, Literal: entryOut.Literal})
					result.keys[key] = struct{}{}
					result.ledger.addApplied(entryOut.Record.OriginalBytes, len(entryOut.Literal), entryOut.Record.Category, true)
					if !preview {
						result.pending = append(result.pending, firstForwardPending{key: key, entry: entryOut})
					}
				} else if reason != "" {
					result.ledger.addKept(reason)
				}
				continue
			}
			if reason, kept := state.KeepReason(key); kept {
				result.ledger.addKept(reason)
				continue
			}
			text, ok := e.firstForwardText(req.Body, resultItem, part)
			if !ok {
				if roundIndex == newest && partWidth(part) >= e.cfg.FirstForwardMinBytes {
					if !preview {
						state.Keep(key, FirstForwardFallbackDecode)
					}
					result.ledger.addKept(FirstForwardFallbackDecode)
				}
				continue
			}
			if e.turn != nil && e.turn.reference(resultItem.ToolName, text) == "" {
				continue
			}
			if strings.HasPrefix(strings.TrimSpace(text), PointerMarker) {
				continue
			}
			if restoring {
				name := archiveName(text)
				if record, found := state.RestoredRecord(name); found {
					entry, applied, reason := e.restoreFirstForwardEntry(req, state, key, resultItem, part, text, name, record, preview, result.ledger)
					if applied {
						result.replacements = append(result.replacements, Replacement{Span: part, Literal: entry.Literal})
						result.keys[key] = struct{}{}
						result.ledger.addApplied(len(text), len(entry.Literal), record.Category, true)
						if !preview {
							result.pending = append(result.pending, firstForwardPending{key: key, entry: entry, restored: true})
						}
					} else if reason != "" {
						result.ledger.addKept(reason)
					}
					continue
				}
			}
			if roundIndex != newest {
				continue
			}
			if len(text) < e.cfg.FirstForwardMinBytes {
				if !preview {
					state.Keep(key, FirstForwardFallbackBelowThreshold)
				}
				result.ledger.addKept(FirstForwardFallbackBelowThreshold)
				continue
			}
			decision := ClassifyFirstForward(text, conv.LastUserText, resultItem.ToolName, resultItem.InputSummary)
			if decision.Preserve == FirstForwardPreserveSource && (resultItem.Failed || resultItem.ErrorText) {
				decision.Preserve, decision.Reason = FirstForwardPreserveError, FirstForwardPreserveError
			}
			if decision.Safe && failureOutputNeedsFull(text, resultItem.Failed || resultItem.ErrorText) {
				decision.Safe = false
				decision.Preserve = FirstForwardPreserveError
				decision.Reason = FirstForwardPreserveError
				decision.Category = ""
			}
			if !decision.Safe {
				reason := decision.Reason
				if reason == "" {
					reason = FirstForwardPreserveUnknown
				}
				if !preview {
					state.Keep(key, reason)
				} else if reason != FirstForwardPreserveUnknown {
					// Preview has no state write to block a same-request large fold.
					result.keys[key] = struct{}{}
				}
				result.ledger.addKept(reason)
				continue
			}
			entry, applied, reason := e.newFirstForwardEntry(req, resultItem, part, text, decision, preview, result.ledger)
			if !applied {
				if !preview {
					state.Keep(key, reason)
				}
				result.ledger.addKept(reason)
				continue
			}
			result.replacements = append(result.replacements, Replacement{Span: part, Literal: entry.Literal})
			result.keys[key] = struct{}{}
			result.ledger.addApplied(len(text), len(entry.Literal), decision.Category, false)
			if !preview {
				result.pending = append(result.pending, firstForwardPending{key: key, entry: entry})
			}
		}
	}
	return result
}

func partWidth(part Span) int { return part.End - part.Start }

func partLooksFolded(body []byte, part Span) bool {
	if !part.Valid() || part.Start < 0 || part.End > len(body) {
		return false
	}
	trimmed := bytes.TrimLeft(body[part.Start:part.End], " \t\r\n\"")
	return bytes.HasPrefix(trimmed, []byte(PointerMarker))
}

func (e *Engine) firstForwardText(body []byte, item Result, part Span) (string, bool) {
	single := item
	single.Parts = []Span{part}
	return e.adapter.Text(body, single)
}

func (e *Engine) firstForwardLiteral(req Request, item Result, text, archivePath, category string, lines int) string {
	return e.adapter.Encode(e.pointer(PointerInput{
		ToolName:      item.ToolName,
		InputSummary:  item.InputSummary,
		Text:          text,
		ArchivePath:   archivePath,
		Failed:        item.Failed,
		ErrorText:     item.ErrorText || LooksLikeErrorText(text),
		FirstForward:  true,
		Category:      category,
		Lines:         lines,
		OriginalBytes: len(text),
		ReadContextID: req.ContextID,
	}))
}

func (e *Engine) newFirstForwardEntry(req Request, item Result, part Span, text string, decision FirstForwardDecision, preview bool, ledger *FirstForwardLedger) (FirstForwardEntry, bool, string) {
	width := partWidth(part)
	if preview {
		archivePath, _ := e.archiveRef(item.ToolName, text, false)
		if archivePath == "" {
			return FirstForwardEntry{}, false, FirstForwardFallbackArchive
		}
		literal := e.firstForwardLiteral(req, item, text, archivePath, decision.Category, decision.Lines)
		if len(literal) >= width || width-len(literal) < e.cfg.FirstForwardMinSavings {
			return FirstForwardEntry{}, false, FirstForwardFallbackNotSmaller
		}
		return FirstForwardEntry{
			Record: FirstForwardRecord{
				TS:            req.Now.Unix(),
				Name:          archiveName(text),
				Category:      decision.Category,
				OriginalBytes: len(text),
				CompactBytes:  len(literal),
				Lines:         decision.Lines,
			},
			Path: archivePath, Literal: literal,
		}, true, ""
	}
	ledger.ArchiveAttempts++
	archivePath, err := e.archiveRef(item.ToolName, text, true)
	if err != nil {
		ledger.ArchiveFailures++
		return FirstForwardEntry{}, false, FirstForwardFallbackArchive
	}
	ledger.ArchiveOK++
	literal := e.firstForwardLiteral(req, item, text, archivePath, decision.Category, decision.Lines)
	if len(literal) >= width || width-len(literal) < e.cfg.FirstForwardMinSavings {
		return FirstForwardEntry{}, false, FirstForwardFallbackNotSmaller
	}
	entry := FirstForwardEntry{
		Record: FirstForwardRecord{
			TS:            req.Now.Unix(),
			Name:          archiveName(text),
			Category:      decision.Category,
			OriginalBytes: len(text),
			CompactBytes:  len(literal),
			Lines:         decision.Lines,
		},
		Path: archivePath, Literal: literal,
	}
	return entry, true, ""
}

func (e *Engine) reuseFirstForwardEntry(req Request, state *FirstForwardState, key PointerCacheKey, item Result, part Span, entry FirstForwardEntry, preview bool, ledger *FirstForwardLedger) (bool, FirstForwardEntry, string) {
	if e.turn != nil {
		if _, ok := e.turn.lookup(entry.Path); !ok {
			return false, entry, FirstForwardFallbackArchive
		}
		return len(entry.Literal) < partWidth(part), entry, ""
	}
	if firstForwardArchiveUsable(entry.Path, entry.Record.OriginalBytes) {
		if len(entry.Literal) >= partWidth(part) {
			return false, entry, FirstForwardFallbackNotSmaller
		}
		return true, entry, ""
	}
	if preview {
		return false, entry, FirstForwardFallbackArchive
	}
	text, ok := e.firstForwardText(req.Body, item, part)
	if !ok {
		return false, entry, FirstForwardFallbackDecode
	}
	ledger.ArchiveAttempts++
	archivePath, err := e.archiveRef(item.ToolName, text, true)
	if err != nil {
		ledger.ArchiveFailures++
		return false, entry, FirstForwardFallbackArchive
	}
	ledger.ArchiveOK++
	entry.Path = archivePath
	entry.Literal = e.firstForwardLiteral(req, item, text, archivePath, entry.Record.Category, entry.Record.Lines)
	entry.Record.CompactBytes = len(entry.Literal)
	if len(entry.Literal) >= partWidth(part) {
		return false, entry, FirstForwardFallbackNotSmaller
	}
	return true, entry, ""
}

func (e *Engine) restoreFirstForwardEntry(req Request, state *FirstForwardState, key PointerCacheKey, item Result, part Span, text, name string, record FirstForwardRecord, preview bool, ledger *FirstForwardLedger) (FirstForwardEntry, bool, string) {
	if e.archive == nil {
		return FirstForwardEntry{}, false, FirstForwardFallbackArchive
	}
	archivePath := filepath.Join(e.archive.Dir(), name)
	if !firstForwardArchiveUsable(archivePath, record.OriginalBytes) {
		if preview {
			return FirstForwardEntry{}, false, FirstForwardFallbackArchive
		}
		ledger.ArchiveAttempts++
		written, err := e.archiveRef(item.ToolName, text, true)
		if err != nil {
			ledger.ArchiveFailures++
			return FirstForwardEntry{}, false, FirstForwardFallbackArchive
		}
		ledger.ArchiveOK++
		archivePath = written
	}
	literal := e.firstForwardLiteral(req, item, text, archivePath, record.Category, record.Lines)
	if len(literal) >= partWidth(part) || partWidth(part)-len(literal) < e.cfg.FirstForwardMinSavings {
		return FirstForwardEntry{}, false, FirstForwardFallbackNotSmaller
	}
	record.Name = name
	record.OriginalBytes = len(text)
	record.CompactBytes = len(literal)
	return FirstForwardEntry{Record: record, Path: archivePath, Literal: literal}, true, ""
}

func firstForwardArchiveUsable(path string, size int) bool {
	if path == "" || size <= 0 {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 && info.Size() == int64(size)
}
