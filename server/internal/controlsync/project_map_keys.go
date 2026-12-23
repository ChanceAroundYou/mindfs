package controlsync

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

func validateProjectMapData(d projectMapData) error {
	if d.Version != projectMapFileVersion {
		return fmt.Errorf("controlsync: unsupported project map version %d", d.Version)
	}
	for id, identity := range d.Projects {
		if id != identity.ProjectID || validateProjectID(id) != nil {
			return fmt.Errorf("controlsync: project map has invalid project id %q", id)
		}
		if err := validateProjectName(identity.Name); err != nil {
			return err
		}
	}
	for key, slot := range d.Slots {
		want, err := projectSlotSuffix(slot.NodeID, slot.RootID)
		if err != nil {
			return err
		}
		if key != want || slot.Revision < 1 {
			return fmt.Errorf("controlsync: project map has invalid slot %q", key)
		}
		if err := validateRootInstance(slot.RootInstance); err != nil {
			return err
		}
		if err := validateProjectID(slot.ProjectID); err != nil {
			return err
		}
		if _, ok := d.Projects[slot.ProjectID]; !ok {
			return fmt.Errorf("controlsync: project map slot %q references missing project %q", key, slot.ProjectID)
		}
	}
	for instance, owner := range d.RootInstances {
		if err := validateRootInstance(instance); err != nil {
			return err
		}
		if owner.RootInstance != instance || validateRootObservationParts(owner.NodeID, owner.RootID) != nil {
			return fmt.Errorf("controlsync: project map has invalid root instance owner %q", instance)
		}
		if err := validateProjectID(owner.ProjectID); err != nil {
			return err
		}
		if _, ok := d.Projects[owner.ProjectID]; !ok {
			return fmt.Errorf("controlsync: root instance %q references missing project %q", instance, owner.ProjectID)
		}
	}
	for suffix := range d.Tombstones {
		if _, _, err := decodeProjectSlotSuffix(suffix); err != nil {
			return fmt.Errorf("controlsync: project map has invalid tombstone %q", suffix)
		}
	}
	return nil
}

func allocateProjectID(nodeID, rootID, instance string) string {
	sum := sha256.Sum256([]byte(nodeID + "\x00" + rootID + "\x00" + instance))
	return projectIDPrefix + hex.EncodeToString(sum[:12])
}

func projectDisplayName(obs RootObservation) string {
	name := strings.TrimSpace(obs.Name)
	if name == "" {
		name = strings.TrimSpace(obs.RootID)
	}
	return name
}

func validateRootObservation(obs RootObservation) error {
	if err := validateRootObservationParts(obs.NodeID, obs.RootID); err != nil {
		return err
	}
	if err := validateRootInstance(obs.RootInstance); err != nil {
		return err
	}
	return validateProjectName(projectDisplayName(obs))
}

func validateRootObservationParts(nodeID, rootID string) error {
	if !utf8.ValidString(nodeID) || !utf8.ValidString(rootID) {
		return fmt.Errorf("%w: id is not valid UTF-8", ErrInvalidProjectRoot)
	}
	if nodeID == "" || rootID == "" || strings.TrimSpace(nodeID) == "" || strings.TrimSpace(rootID) == "" {
		return fmt.Errorf("%w: node_id and root_id are required", ErrInvalidProjectRoot)
	}
	if strings.ContainsAny(nodeID, "/\\") || rootID == "." || rootID == ".." || strings.ContainsAny(rootID, "/\\") {
		return fmt.Errorf("%w: node_id/root_id must be single path segments", ErrInvalidProjectRoot)
	}
	if len(nodeID) > maxProjectRootPartBytes || len(rootID) > maxProjectRootPartBytes {
		return fmt.Errorf("%w: root id too long", ErrInvalidProjectRoot)
	}
	if hasControlRune(nodeID) || hasControlRune(rootID) {
		return fmt.Errorf("%w: id contains control character", ErrInvalidProjectRoot)
	}
	if _, err := projectSlotSuffix(nodeID, rootID); err != nil {
		return err
	}
	return nil
}

func validateRootInstance(instance string) error {
	if instance == "" || strings.TrimSpace(instance) == "" || !utf8.ValidString(instance) {
		return fmt.Errorf("%w: root_instance required", ErrInvalidProjectRoot)
	}
	if len(instance) > maxRootInstanceBytes || hasControlRune(instance) {
		return fmt.Errorf("%w: invalid root_instance", ErrInvalidProjectRoot)
	}
	if _, err := projectInstanceKey(instance); err != nil {
		return err
	}
	return nil
}

func validateProjectName(name string) error {
	if !utf8.ValidString(name) || len(name) > maxProjectNameBytes || hasControlRune(name) {
		return fmt.Errorf("%w: invalid project name", ErrInvalidProjectRoot)
	}
	return nil
}

func validateProjectID(id string) error {
	if id == "" || len(id) > 64 {
		return fmt.Errorf("%w: invalid project id %q", ErrInvalidProjectRoot, id)
	}
	for i, r := range id {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			i > 0 && (r == '_' || r == '-' || r == '.')
		if !ok {
			return fmt.Errorf("%w: invalid project id %q", ErrInvalidProjectRoot, id)
		}
	}
	return nil
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func projectSlotSuffix(nodeID, rootID string) (string, error) {
	suffix := base64.RawURLEncoding.EncodeToString([]byte(nodeID)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(rootID))
	if err := ValidateRecordKey(projectRevisionPrefix + suffix); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidProjectRoot, err)
	}
	return suffix, nil
}

func decodeProjectSlotSuffix(suffix string) (string, string, error) {
	parts := strings.Split(suffix, ".")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("%w: invalid project slot key", ErrInvalidProjectRoot)
	}
	nodeRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", "", fmt.Errorf("%w: invalid project slot key", ErrInvalidProjectRoot)
	}
	rootRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", "", fmt.Errorf("%w: invalid project slot key", ErrInvalidProjectRoot)
	}
	nodeID, rootID := string(nodeRaw), string(rootRaw)
	want, err := projectSlotSuffix(nodeID, rootID)
	if err != nil || want != suffix {
		return "", "", fmt.Errorf("%w: non-canonical project slot key", ErrInvalidProjectRoot)
	}
	return nodeID, rootID, nil
}

func projectKey(projectID string) string { return projectKeyPrefix + projectID }

func projectRevisionKey(nodeID, rootID string) string {
	suffix, _ := projectSlotSuffix(nodeID, rootID)
	return projectRevisionPrefix + suffix
}

func projectMappingKey(nodeID, rootID string) string {
	suffix, _ := projectSlotSuffix(nodeID, rootID)
	return projectMappingPrefix + suffix
}

func projectInstanceKey(instance string) (string, error) {
	key := projectInstancePrefix + base64.RawURLEncoding.EncodeToString([]byte(instance))
	if err := ValidateRecordKey(key); err != nil {
		return "", fmt.Errorf("%w: invalid root_instance", ErrInvalidProjectRoot)
	}
	return key, nil
}
