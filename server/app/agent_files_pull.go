package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"mindfs/internal/codexsync"
)

// pullManagedFiles keeps a per-file acknowledged baseline so interrupted pulls
// can resume without treating already applied files as local edits.
func pullManagedFiles(ctx context.Context, a *localAdmin, p codexsync.Paths, apply func() error) (err error) {
	if a.opts.Relay == nil {
		return fmt.Errorf("independent relay credentials unavailable")
	}
	relay := a.opts.Relay
	cred := transferCredential{token: strings.TrimSpace(relay.Token), instance: strings.TrimSpace(relay.InstanceID), role: string(a.role), caFile: relay.CAFile}
	if cred.token == "" || cred.instance == "" {
		return fmt.Errorf("independent relay credentials unavailable")
	}
	base := relayBaseFromConfig(relay.PrimaryURL)
	if base == "" {
		return fmt.Errorf("controller URL unavailable")
	}
	client, err := transferHTTPClient(cred)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	q := url.Values{"instance_id": {cred.instance}, "role": {cred.role}}
	receipt := func(state string) {
		v := url.Values{}
		for k, x := range q {
			v[k] = x
		}
		v.Set("state", state)
		_, _ = a.transferHTTPWithClient(ctx, "POST", base, "/api/control-sync/agent-files/receipt?"+v.Encode(), cred, nil, true, 1024, client)
	}
	state := "error"
	defer func() {
		if ctx.Err() == nil {
			receipt(state)
		}
	}()
	type entry struct {
		Digest string `json:"digest"`
		Exec   bool   `json:"exec"`
	}
	local, err := codexsync.ManagedFiles(p)
	if err != nil {
		return err
	}
	baselinePath := filepath.Join(p.StateDir, "managed-pull-baseline.json")
	journalPath := filepath.Join(p.StateDir, "managed-pull-journal.json")
	baseline := map[string]entry{}
	if b, e := os.ReadFile(baselinePath); e == nil {
		if json.Unmarshal(b, &baseline) != nil || baseline == nil {
			return fmt.Errorf("invalid managed baseline")
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	var journal struct {
		Previous map[string]entry  `json:"previous"`
		Target   map[string]entry  `json:"target"`
		Before   map[string][]byte `json:"before"`
	}
	if b, e := os.ReadFile(journalPath); e == nil {
		if json.Unmarshal(b, &journal) != nil || journal.Previous == nil || journal.Target == nil || journal.Before == nil {
			return fmt.Errorf("invalid managed journal")
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	save := func(path string, v any) error {
		if e := os.MkdirAll(p.StateDir, 0700); e != nil {
			return e
		}
		b, e := json.Marshal(v)
		if e != nil {
			return e
		}
		f, e := os.CreateTemp(p.StateDir, ".managed-state-")
		if e != nil {
			return e
		}
		n := f.Name()
		defer os.Remove(n)
		if e = f.Chmod(0600); e == nil {
			_, e = f.Write(b)
		}
		if c := f.Close(); e == nil {
			e = c
		}
		if e != nil {
			return e
		}
		return os.Rename(n, path)
	}
	rollback := func() error {
		current, e := codexsync.ManagedFiles(p)
		if e != nil {
			return e
		}
		union := map[string]bool{}
		for name := range journal.Previous {
			union[name] = true
		}
		for name := range journal.Target {
			union[name] = true
		}
		// Check every path before restoring any of them.
		for name := range union {
			old, had := journal.Previous[name]
			next, wanted := journal.Target[name]
			digest, exists := current[name]
			if !exists {
				if had && wanted {
					return fmt.Errorf("managed rollback missing %s", name)
				}
				continue
			}
			if (!had || digest != old.Digest) && (!wanted || digest != next.Digest) {
				return fmt.Errorf("managed rollback conflict: %s", name)
			}
			mode, e := codexsync.ManagedMode(p, name)
			if e != nil {
				return e
			}
			if (!had || mode != old.Exec) && (!wanted || mode != next.Exec) && !(wanted && digest == next.Digest && !mode) {
				return fmt.Errorf("managed rollback mode conflict: %s", name)
			}
		}
		for name := range union {
			old, had := journal.Previous[name]
			next, wanted := journal.Target[name]
			digest, exists := current[name]
			if !had {
				if exists && wanted {
					if e := codexsync.ManagedRetire(p, name, next.Digest); e != nil {
						return e
					}
				}
				continue
			}
			if exists && digest == old.Digest {
				if e := codexsync.ManagedSetMode(p, name, old.Digest, old.Exec); e != nil {
					return e
				}
				continue
			}
			data, ok := journal.Before[name]
			if !ok {
				return fmt.Errorf("managed rollback data missing: %s", name)
			}
			base := ""
			if exists {
				base = digest
			}
			if e := codexsync.ManagedWrite(p, name, base, data); e != nil {
				return e
			}
			if e := codexsync.ManagedSetMode(p, name, old.Digest, old.Exec); e != nil {
				return e
			}
		}
		return nil
	}
	if journal.Target != nil {
		old, _ := json.Marshal(baseline)
		finished, _ := json.Marshal(journal.Target)
		if string(old) != string(finished) || !codexsync.ManagedReady(p) {
			if e := rollback(); e != nil {
				state = "conflict"
				return e
			}
			baseline = journal.Previous
			if e := save(baselinePath, baseline); e != nil {
				return e
			}
			local, err = codexsync.ManagedFiles(p)
			if err != nil {
				return err
			}
		}
		if e := os.Remove(journalPath); e != nil && !os.IsNotExist(e) {
			return e
		}
		journal.Target = nil
		journal.Previous = nil
		journal.Before = nil
	}

	raw, err := a.transferHTTPWithClient(ctx, "GET", base, "/api/control-sync/agent-files/manifest?"+q.Encode(), cred, nil, true, 8<<20, client)
	if err != nil {
		return err
	}
	var manifest struct {
		Files map[string]string `json:"files"`
		Modes map[string]bool   `json:"modes"`
	}
	if json.Unmarshal(raw, &manifest) != nil || manifest.Files == nil || manifest.Modes == nil || len(manifest.Files) != len(manifest.Modes) {
		return fmt.Errorf("invalid managed manifest")
	}
	target := map[string]entry{}
	names := make([]string, 0, len(manifest.Files))
	for name, d := range manifest.Files {
		mode, ok := manifest.Modes[name]
		if runtime.GOOS == "windows" {
			mode = false
		}
		if !ok || len(d) != 64 || strings.ToLower(d) != d {
			return fmt.Errorf("invalid managed manifest")
		}
		if _, e := hex.DecodeString(d); e != nil {
			return fmt.Errorf("invalid managed digest")
		}
		target[name] = entry{d, mode}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(target) == 0 || target["AGENTS.md"].Digest == "" {
		return fmt.Errorf("controller managed manifest is incomplete")
	}

	for name, d := range local {
		prev, known := baseline[name]
		if !known {
			if wanted, exists := target[name]; exists && !(journal.Target != nil && journal.Target[name] == wanted && d == wanted.Digest) {
				state = "conflict"
				return fmt.Errorf("unregistered managed file: %s", name)
			}
			continue
		}
		mode, e := codexsync.ManagedMode(p, name)
		if e != nil {
			return e
		}
		current := entry{d, mode}
		if current != prev {
			if journal.Target == nil || journal.Previous[name] != prev || journal.Target[name].Digest != current.Digest {
				state = "conflict"
				return fmt.Errorf("local managed file conflict: %s", name)
			}
		}
	}
	// Missing previously managed files are local modifications, except when a
	// recorded transaction was already retiring that file.
	for name := range baseline {
		if _, ok := local[name]; !ok {
			if journal.Target == nil {
				state = "conflict"
				return fmt.Errorf("local managed file missing: %s", name)
			}
			if _, still := journal.Target[name]; still {
				state = "conflict"
				return fmt.Errorf("local managed file missing: %s", name)
			}
		}
	}
	staged := map[string][]byte{}
	total := 0
	for _, name := range names {
		next := target[name]
		if local[name] == next.Digest {
			continue
		}
		v := url.Values{}
		for k, x := range q {
			v[k] = x
		}
		v.Set("name", name)
		v.Set("digest", next.Digest)
		data, e := a.transferHTTPWithClient(ctx, "GET", base, "/api/control-sync/agent-files/content?"+v.Encode(), cred, nil, true, 16<<20, client)
		if e != nil {
			return e
		}
		total += len(data)
		if total > 128<<20 {
			return fmt.Errorf("managed snapshot too large")
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != next.Digest {
			return fmt.Errorf("managed file digest mismatch")
		}
		staged[name] = data
	}
	changes := len(staged) > 0 || len(baseline) != len(target)
	for name, next := range target {
		if baseline[name] != next {
			changes = true
		}
	}
	if changes {
		journal.Previous = baseline
		journal.Target = target
		journal.Before = map[string][]byte{}
		for name, old := range baseline {
			if next, ok := target[name]; !ok || next != old {
				data, e := codexsync.ManagedRead(p, name)
				if e != nil {
					return e
				}
				journal.Before[name] = data
			}
		}
		if e := save(journalPath, journal); e != nil {
			return e
		}
		committed := false
		defer func() {
			if committed {
				return
			}
			if e := rollback(); e != nil {
				err = errors.Join(err, fmt.Errorf("managed rollback: %w", e))
				state = "conflict"
				return
			}
			if e := save(baselinePath, baseline); e != nil {
				err = errors.Join(err, e)
				return
			}
			if e := os.Remove(journalPath); e != nil && !os.IsNotExist(e) {
				err = errors.Join(err, e)
			}
		}()
		for _, name := range names {
			next := target[name]
			if data, ok := staged[name]; ok {
				if e := codexsync.ManagedWrite(p, name, local[name], data); e != nil {
					state = "conflict"
					return e
				}
			}
			mode, e := codexsync.ManagedMode(p, name)
			if e != nil {
				return e
			}
			if mode != next.Exec {
				if e = codexsync.ManagedSetMode(p, name, next.Digest, next.Exec); e != nil {
					state = "conflict"
					return e
				}
			}
		}
		for name, prev := range baseline {
			if _, ok := target[name]; !ok {
				if _, exists := local[name]; exists {
					if e := codexsync.ManagedRetire(p, name, prev.Digest); e != nil {
						state = "conflict"
						return e
					}
				}
			}
		}
		if err = apply(); err != nil {
			return err
		}
		if err = save(baselinePath, target); err != nil {
			return err
		}
		if !codexsync.ManagedReady(p) {
			if err = codexsync.MarkManagedReady(p); err != nil {
				return err
			}
		}
		committed = true
		if err = os.Remove(journalPath); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else {
		if err = apply(); err != nil {
			return err
		}
		if !codexsync.ManagedReady(p) {
			if err = codexsync.MarkManagedReady(p); err != nil {
				return err
			}
		}
	}

	state = "synced"
	return nil
}
