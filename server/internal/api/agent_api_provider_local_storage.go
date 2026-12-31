package api

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"mindfs/internal/codexsync"
)

// Provider edits in the device UI are local overlays. Managed metadata is only
// changed by the authoritative file editor; API keys remain on this device.
type localProviderOverlay struct {
	Providers []agentAPIProvider `json:"providers"`
	Hidden    []string           `json:"hidden"`
}

func localProviderOverlayPath(p codexsync.Paths) string {
	return filepath.Join(p.MindFSConfig, "agent-providers-local.json")
}
func readAgentAPIProviders() ([]agentAPIProvider, error) {
	base, err := readAgentAPIProviderBase()
	if err != nil {
		return nil, err
	}
	p, err := codexsync.ResolvePaths()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(localProviderOverlayPath(p))
	if os.IsNotExist(err) {
		raw = []byte(`{"providers":[],"hidden":[]}`)
		err = nil
	}
	if err != nil {
		return nil, err
	}
	var overlay localProviderOverlay
	if err = json.Unmarshal(raw, &overlay); err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, id := range overlay.Hidden {
		hidden[id] = true
	}
	replacements := map[string]agentAPIProvider{}
	for _, v := range overlay.Providers {
		replacements[v.ID] = v
	}
	out := make([]agentAPIProvider, 0, len(base)+len(overlay.Providers))
	for _, v := range base {
		if hidden[v.ID] {
			continue
		}
		if replacement, ok := replacements[v.ID]; ok {
			v = replacement
			delete(replacements, v.ID)
		}
		out = append(out, v)
	}
	for _, v := range overlay.Providers {
		if _, ok := replacements[v.ID]; ok {
			out = append(out, v)
			delete(replacements, v.ID)
		}
	}
	secrets, err := codexsync.ReadLocalProviderSecrets(p.LocalSecrets)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if key, ok := secrets[out[i].ID]; ok {
			out[i].APIKey = key
		}
	}
	return out, nil
}
func writeLocalAgentAPIProviders(p codexsync.Paths, providers []agentAPIProvider) error {
	base, err := readAgentAPIProviderBase()
	if err != nil {
		return err
	}
	byID := map[string]agentAPIProvider{}
	for _, v := range base {
		byID[v.ID] = v
	}
	oldSecrets, err := codexsync.ReadLocalProviderSecrets(p.LocalSecrets)
	if err != nil {
		return err
	}
	secrets := map[string]string{}
	for k, v := range oldSecrets {
		secrets[k] = v
	}
	seen := map[string]bool{}
	overlay := localProviderOverlay{Providers: []agentAPIProvider{}, Hidden: []string{}}
	for _, v := range providers {
		if v.ID == "" || seen[v.ID] {
			return errors.New("invalid provider ID")
		}
		seen[v.ID] = true
		if v.APIKey != "" {
			secrets[v.ID] = v.APIKey
		}
		v.APIKey = ""
		original, ok := byID[v.ID]
		original.APIKey = ""
		original.UpdatedAt = v.UpdatedAt
		if !ok || !reflect.DeepEqual(original, v) {
			overlay.Providers = append(overlay.Providers, v)
		}
	}
	for _, v := range base {
		if !seen[v.ID] {
			overlay.Hidden = append(overlay.Hidden, v.ID)
		}
	}
	data, err := json.MarshalIndent(overlay, "", "  ")
	if err != nil {
		return err
	}
	if err = codexsync.WriteLocalProviderSecrets(p.LocalSecrets, secrets); err != nil {
		return err
	}
	if err = codexsync.MarkProviderMigrationComplete(p); err != nil {
		return err
	}
	if err = os.MkdirAll(p.MindFSConfig, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(p.MindFSConfig, ".providers-local-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(append(data, '\n'))
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, localProviderOverlayPath(p))
}
