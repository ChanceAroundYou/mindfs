package fold

import (
	"os"
	"strings"
)

// Render outcome kinds.
type renderSkip int

const (
	renderOK renderSkip = iota
	renderSkipDecode
	renderSkipArchive
	renderSkipTooBig
	// renderSkipFolded is a candidate whose text is already one of our pointers.
	renderSkipFolded
)

// rendered is the replacement for one candidate plus the numbers the log and
// the ledger report.
type rendered struct {
	replacement Replacement
	tokens      int
	textBytes   int
	// savedBytes is how much smaller the pointer is than the wire span it
	// replaces. A block that saves a trivial amount is not worth an archive
	// file and a pointer line, so this — not a token floor — decides whether a
	// candidate is committed.
	savedBytes int
	// path is the archive file backing this pointer. Its base name is the
	// block's stable identity across restarts.
	path string
}

// probeNet estimates one candidate's net token saving: original decoded text
// tokens minus the encoded pointer-card tokens. It never writes an archive,
// mutates the pointer cache, or changes the body, so both the pending
// accumulation and shadow rehearsal can use it safely.
func (e *Engine) probeNet(body []byte, candidate Candidate) (int, bool) {
	span := candidate.Result.Parts[0]
	spanLen := span.End - span.Start
	if e.cache != nil {
		if entry, hit := e.cache.Get(candidate.Key); hit {
			pathOK := false
			if e.archive != nil && entry.Path != "" && entry.Bytes > 0 {
				if info, err := os.Stat(entry.Path); err == nil && info.Size() == int64(entry.Bytes) {
					pathOK = true
				}
			}
			if pathOK && len(entry.Literal) < spanLen && spanLen-len(entry.Literal) >= FoldMinBlockSavings && entry.Tokens > 0 {
				return entry.Tokens - EstimateTokens(entry.Literal), true
			}
		}
	}
	text, ok := e.adapter.Text(body, candidate.Result)
	if !ok || text == "" || strings.HasPrefix(text, PointerMarker) {
		return 0, false
	}
	archivePath, err := e.archiveRef(candidate.Result.ToolName, text, false)
	if err != nil {
		return 0, false
	}
	literal := e.adapter.Encode(e.pointer(PointerInput{
		ToolName:     candidate.Result.ToolName,
		InputSummary: candidate.Result.InputSummary,
		Text:         text,
		ArchivePath:  archivePath,
		ErrorText:    candidate.Result.ErrorText || LooksLikeErrorText(text),
		Failed:       candidate.Result.Failed,
	}))
	if len(literal) >= spanLen || spanLen-len(literal) < FoldMinBlockSavings {
		return 0, false
	}
	return EstimateTokens(text) - EstimateTokens(literal), true
}

// render produces the pointer for one candidate, reusing the archive and the
// encoded literal when they are still valid.
func (e *Engine) render(body []byte, candidate Candidate) (rendered, renderSkip) {
	span := candidate.Result.Parts[0]
	spanLen := span.End - span.Start
	if entry, hit := e.cache.Get(candidate.Key); hit {
		// The sweep can have removed the archive since the entry was written. A
		// pointer to a missing file is worse than a full-size result, so verify
		// before reusing it.
		if info, err := os.Stat(entry.Path); err == nil && info.Size() == int64(entry.Bytes) && len(entry.Literal) < spanLen {
			return rendered{
				replacement: Replacement{Span: span, Literal: entry.Literal},
				tokens:      entry.Tokens,
				textBytes:   entry.Bytes,
				savedBytes:  spanLen - len(entry.Literal),
				path:        entry.Path,
			}, renderOK
		}
	}
	text, ok := e.adapter.Text(body, candidate.Result)
	if !ok || text == "" {
		return rendered{}, renderSkipDecode
	}
	// Never fold a pointer. A folded block that is still large on the wire — a
	// multi-block result whose biggest block is our own card — would otherwise
	// get an archive of the card and a pointer to the pointer, one level deeper
	// on every turn.
	if strings.HasPrefix(text, PointerMarker) {
		return rendered{}, renderSkipFolded
	}
	archivePath, err := e.archiveRef(candidate.Result.ToolName, text, true)
	if err != nil {
		return rendered{}, renderSkipArchive
	}
	tokens := EstimateTokens(text)
	literal := e.adapter.Encode(e.pointer(PointerInput{
		ToolName:     candidate.Result.ToolName,
		InputSummary: candidate.Result.InputSummary,
		Text:         text,
		ArchivePath:  archivePath,
		ErrorText:    candidate.Result.ErrorText || LooksLikeErrorText(text),
		Failed:       candidate.Result.Failed,
	}))
	// A fold that is not smaller is not a fold. This is the backstop for the
	// excerpt bound: whatever the reason, a pointer that costs more bytes than
	// the result it replaces would make every subsequent turn bigger,
	// permanently.
	if len(literal) >= spanLen {
		return rendered{}, renderSkipTooBig
	}
	e.cache.Put(candidate.Key, CachedPointer{
		Literal: literal,
		Path:    archivePath,
		Tokens:  tokens,
		Bytes:   len(text),
	})
	return rendered{
		replacement: Replacement{Span: span, Literal: literal},
		tokens:      tokens,
		textBytes:   len(text),
		savedBytes:  spanLen - len(literal),
		path:        archivePath,
	}, renderOK
}
