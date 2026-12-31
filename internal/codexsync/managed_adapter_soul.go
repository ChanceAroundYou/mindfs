package codexsync

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const managedSoulBegin = "<!-- BEGIN GLOBAL AGENTS (generated from ~/.agents/AGENTS.md by scripts/sync-soul.py; do not edit here) -->"
const managedSoulEnd = "<!-- END GLOBAL AGENTS -->"

var managedSoulSection = regexp.MustCompile(`^## ([0-9]+)\. `)

func managedSoul(p Paths, home string, base []byte) error {
	path := filepath.Join(home, "SOUL.md")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := strings.Split(string(base), "\n")
	sections := []string{}
	var block []string
	skip := false
	flush := func() {
		if len(block) > 0 && !skip {
			sections = append(sections, strings.TrimSpace(strings.Join(block, "\n")))
		}
	}
	for _, line := range lines {
		if match := managedSoulSection.FindStringSubmatch(line); match != nil {
			flush()
			block = []string{line}
			skip = match[1] == "5"
		} else if len(block) > 0 {
			block = append(block, line)
		}
	}
	flush()
	if len(sections) == 0 {
		return fmt.Errorf("managed adapter: no global instruction sections for Hermes")
	}
	expected := managedSoulBegin + "\n\n" + strings.Join(sections, "\n\n") + "\n\n" + managedSoulEnd
	current := string(raw)
	start, end := strings.Index(current, managedSoulBegin), strings.Index(current, managedSoulEnd)
	if (start < 0) != (end < 0) || start >= 0 && end < start {
		return fmt.Errorf("managed adapter: malformed Hermes SOUL markers")
	}
	statePath := filepath.Join(p.StateDir, "managed-soul-digest")
	digest := func(s string) string { v := sha256.Sum256([]byte(s)); return hex.EncodeToString(v[:]) }
	if start >= 0 {
		end += len(managedSoulEnd)
		previous := current[start:end]
		if previous != expected {
			known, e := os.ReadFile(statePath)
			if e != nil || strings.TrimSpace(string(known)) != digest(previous) {
				return fmt.Errorf("managed adapter: Hermes SOUL block changed locally")
			}
		}
		current = current[:start] + expected + current[end:]
	} else {
		current = strings.TrimRight(current, "\n") + "\n\n" + expected + "\n"
	}
	if current != string(raw) {
		if err = managedLocalConfigWrite(path, []byte(current)); err != nil {
			return err
		}
	}
	if err = os.MkdirAll(p.StateDir, 0700); err != nil {
		return err
	}
	saved, _ := os.ReadFile(statePath)
	if strings.TrimSpace(string(saved)) == digest(expected) {
		return nil
	}
	return atomicWriteFile(statePath, []byte(digest(expected)+"\n"), 0600)
}
