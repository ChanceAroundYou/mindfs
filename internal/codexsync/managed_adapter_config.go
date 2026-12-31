package codexsync

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"gopkg.in/yaml.v3"
)

func managedConfigPaths(p Paths, home string) error {
	legacy := filepath.Join(home, ".agents")
	dsh := os.Getenv("DSH_HOME")
	if dsh == "" {
		dsh = filepath.Join(home, ".dsh")
	}
	profiles, err := os.ReadDir(filepath.Join(dsh, "profiles"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, profile := range profiles {
		if !profile.IsDir() {
			continue
		}
		path := filepath.Join(dsh, "profiles", profile.Name(), "cordis.patch.yml")
		if e := managedDSHConfig(path, filepath.Join(legacy, ".render", "dsh"), filepath.Join(p.AgentsRoot, ".render", "dsh")); e != nil {
			return e
		}
	}
	hermes := os.Getenv("HERMES_HOME")
	if hermes == "" {
		hermes = filepath.Join(home, ".hermes")
	}
	if err := managedHermesConfig(filepath.Join(hermes, "config.yaml"), filepath.Join(hermes, "agents-skills"), legacy, p.AgentsRoot); err != nil {
		return err
	}
	return managedEkkoConfig(filepath.Join(hermes, "hermes-web-ui", ".ekko", "config", "config.json"), legacy, p.AgentsRoot)
}

func managedLocalConfigWrite(path string, data []byte) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("managed adapter: config is not a regular file: %s", path)
	}
	old, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(old) == string(data) {
		return nil
	}
	return atomicWriteFile(path, data, info.Mode().Perm())
}

func managedHermesConfig(path, farm, legacy, root string) error {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err = yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 {
		return nil
	}
	lookup := func(node *yaml.Node, key string) *yaml.Node {
		if node == nil || node.Kind != yaml.MappingNode {
			return nil
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				return node.Content[i+1]
			}
		}
		return nil
	}
	rootNode := doc.Content[0]
	skills := lookup(rootNode, "skills")
	changed := false
	if skills == nil {
		skills = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		rootNode.Content = append(rootNode.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "skills"}, skills)
		changed = true
	}
	if skills.Kind != yaml.MappingNode {
		return fmt.Errorf("managed adapter: Hermes skills is not a mapping")
	}
	dirs := lookup(skills, "external_dirs")
	if dirs == nil {
		dirs = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		skills.Content = append(skills.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "external_dirs"}, dirs)
		changed = true
	}
	if dirs.Kind != yaml.SequenceNode {
		return fmt.Errorf("managed adapter: Hermes skills.external_dirs is not a sequence")
	}
	oldTargets := map[string]bool{filepath.Join(legacy, "skills"): true, filepath.Join(legacy, ".render", "hermes"): true, filepath.Join(root, "skills"): true, filepath.Join(root, ".render", "hermes"): true}
	seenFarm := false
	result := []*yaml.Node{}
	for _, n := range dirs.Content {
		if n.Kind != yaml.ScalarNode {
			return fmt.Errorf("managed adapter: unsupported Hermes external directory")
		}
		value := n.Value
		if oldTargets[value] {
			value = farm
			changed = true
		}
		if value == farm {
			if seenFarm {
				changed = true
				continue
			}
			seenFarm = true
			n.Value = farm
		}
		result = append(result, n)
	}
	if !seenFarm {
		result = append([]*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: farm}}, result...)
		changed = true
	}
	if !changed {
		return nil
	}
	dirs.Content = result
	data, err := yaml.Marshal(&doc)
	if err != nil {
		return err
	}
	return managedLocalConfigWrite(path, data)
}

func managedEkkoConfig(path, legacy, root string) error {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var cfg map[string]any
	if err = json.Unmarshal(raw, &cfg); err != nil {
		return err
	}
	skills, ok := cfg["skills"].(map[string]any)
	if !ok {
		return nil
	}
	profiles, ok := skills["profiles"].(map[string]any)
	if !ok {
		return nil
	}
	changed := false
	oldRender, oldPool := filepath.Join(legacy, ".render", "hermes"), filepath.Join(legacy, "skills")
	newRender, newPool := filepath.Join(root, ".render", "hermes"), filepath.Join(root, "skills")
	for _, v := range profiles {
		profile, ok := v.(map[string]any)
		if !ok {
			continue
		}
		dirs, ok := profile["externalDirectories"].([]any)
		if !ok && profile["externalDirectories"] != nil {
			return fmt.Errorf("managed adapter: invalid Ekko externalDirectories")
		}
		next := make([]any, 0, len(dirs)+2)
		for _, entry := range dirs {
			s, ok := entry.(string)
			if !ok {
				return fmt.Errorf("managed adapter: invalid Ekko externalDirectories")
			}
			switch s {
			case oldRender:
				s = newRender
			case oldPool:
				s = newPool
			}
			next = append(next, s)
		}
		foundRender, foundPool := false, false
		for _, entry := range next {
			if entry == newRender {
				foundRender = true
			}
			if entry == newPool {
				foundPool = true
			}
		}
		prefix := []any{}
		if !foundRender {
			prefix = append(prefix, newRender)
		}
		if !foundPool {
			prefix = append(prefix, newPool)
		}
		if len(prefix) > 0 {
			next = append(prefix, next...)
		}
		if !reflect.DeepEqual(dirs, next) {
			profile["externalDirectories"] = next
			changed = true
		}
	}
	if !changed {
		return nil
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return managedLocalConfigWrite(path, append(data, '\n'))
}

func managedDSHConfig(path, oldPath, newPath string) error {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err = yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 {
		return nil
	}
	seq := doc.Content[0]
	if seq.Kind != yaml.SequenceNode {
		return fmt.Errorf("managed adapter: dsh patch is not a sequence")
	}
	lookup := func(node *yaml.Node, key string) *yaml.Node {
		if node == nil || node.Kind != yaml.MappingNode {
			return nil
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				return node.Content[i+1]
			}
		}
		return nil
	}
	changed := false
	for _, plugin := range seq.Content {
		id := lookup(plugin, "id")
		if id == nil || id.Value != "skill-filesystem" {
			continue
		}
		config := lookup(plugin, "config")
		if config == nil {
			config = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			plugin.Content = append(plugin.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "config"}, config)
			changed = true
		}
		if config.Kind != yaml.MappingNode {
			return fmt.Errorf("managed adapter: dsh skill config is not a mapping")
		}
		dirs := lookup(config, "customSkillDirs")
		if dirs == nil {
			dirs = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			config.Content = append(config.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "customSkillDirs"}, dirs)
			changed = true
		}
		if dirs.Kind != yaml.SequenceNode {
			return fmt.Errorf("managed adapter: dsh customSkillDirs is not a sequence")
		}
		found := false
		for _, n := range dirs.Content {
			if n.Kind != yaml.ScalarNode {
				return fmt.Errorf("managed adapter: invalid dsh customSkillDirs")
			}
			if n.Value == oldPath {
				n.Value = newPath
				changed = true
			}
			if n.Value == newPath {
				found = true
			}
		}
		if !found {
			dirs.Content = append([]*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: newPath}}, dirs.Content...)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return err
	}
	return managedLocalConfigWrite(path, out)
}
