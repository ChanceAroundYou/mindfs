package types

import (
	"strings"
	"unicode/utf8"
)

type messagePart struct{ id, text string }

// MessageText retains the native identity of each appended piece in a turn.
// Its zero value is ready for use.
type MessageText struct{ parts []messagePart }

func (m *MessageText) Append(c MessageChunk) {
	if c.Content != "" {
		m.parts = append(m.parts, messagePart{c.ItemID, c.Content})
	}
}

func (m *MessageText) String() string {
	var b strings.Builder
	for _, p := range m.parts {
		b.WriteString(p.text)
	}
	return b.String()
}

// Correct replaces only the changed region of an item's text. Intervening
// pieces stay in place; offsets are byte offsets in the complete turn.
func (m *MessageText) Correct(c MessageCorrection) (func(int) int, bool) {
	if c.ItemID == "" || !utf8.ValidString(c.Previous) || !utf8.ValidString(c.Content) {
		return nil, false
	}
	var old strings.Builder
	var positions []int
	offset := 0
	found := false
	anchor := 0
	for _, p := range m.parts {
		if p.id == c.ItemID {
			found = true
			anchor = offset + len(p.text)
			old.WriteString(p.text)
			for i := range len(p.text) {
				positions = append(positions, offset+i)
			}
		}
		offset += len(p.text)
	}
	if !found || old.String() != c.Previous {
		return nil, false
	}
	prefix := 0
	for prefix < len(c.Previous) && prefix < len(c.Content) && c.Previous[prefix] == c.Content[prefix] {
		prefix++
	}
	for prefix > 0 && prefix < len(c.Previous) && !utf8.RuneStart(c.Previous[prefix]) {
		prefix--
	}
	suffix := 0
	for suffix < len(c.Previous)-prefix && suffix < len(c.Content)-prefix && c.Previous[len(c.Previous)-1-suffix] == c.Content[len(c.Content)-1-suffix] {
		suffix++
	}
	for suffix > 0 && !utf8.RuneStart(c.Previous[len(c.Previous)-suffix]) {
		suffix--
	}
	insertAt := anchor
	if prefix < len(positions) {
		insertAt = positions[prefix]
	}
	replacement := c.Content[prefix : len(c.Content)-suffix]
	mapping := make([]int, offset+1)
	var parts []messagePart
	var piece strings.Builder
	currentID := ""
	havePiece := false
	flush := func() {
		if havePiece {
			parts = append(parts, messagePart{currentID, piece.String()})
			piece.Reset()
			havePiece = false
		}
	}
	write := func(id, text string) {
		if havePiece && currentID != id {
			flush()
		}
		if !havePiece {
			currentID = id
			havePiece = true
		}
		piece.WriteString(text)
	}
	out, pos, itemPos := 0, 0, 0
	inserted := false
	for _, p := range m.parts {
		for i := range len(p.text) {
			mapping[pos] = out
			if pos == insertAt && !inserted {
				write(c.ItemID, replacement)
				out += len(replacement)
				inserted = true
			}
			keep := p.id != c.ItemID || itemPos < prefix || itemPos >= len(c.Previous)-suffix
			if keep {
				write(p.id, p.text[i:i+1])
				out++
			}
			if p.id == c.ItemID {
				itemPos++
			}
			pos++
		}
	}
	mapping[pos] = out
	if !inserted {
		write(c.ItemID, replacement)
		out += len(replacement)
		mapping[pos] = out
	}
	flush()
	m.parts = parts
	return func(n int) int {
		if n < 0 {
			n = 0
		}
		if n >= len(mapping) {
			n = len(mapping) - 1
		}
		return mapping[n]
	}, true
}
