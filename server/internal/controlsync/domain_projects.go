package controlsync

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// DomainProjects 把 ProjectMap 翻成控制面记录流。
//
// 记录前缀按同步应用顺序设计：project < revision < rootinstance < rootmap。
// 活动映射（rootmap）解绑后从快照消失，由 Store 生成删除记录（墓碑）；版本记录
// （revision）保留解绑后的修订与根实例，保证迟到的旧版本不能复活映射。
type ProjectsDomain struct {
	projectMap *ProjectMap
}

func NewProjectsDomain(m *ProjectMap) *ProjectsDomain {
	return &ProjectsDomain{projectMap: m}
}

func (d *ProjectsDomain) Name() string { return DomainProjects }

func (d *ProjectsDomain) Snapshot(ctx context.Context) ([]Record, error) {
	if d == nil || d.projectMap == nil {
		return nil, errors.New("controlsync: project map required")
	}
	data, err := d.projectMap.snapshotState(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(data.Projects)+2*len(data.Slots)+len(data.RootInstances))
	projectIDs := sortedMapKeys(data.Projects)
	for _, id := range projectIDs {
		rec, err := newRecord(DomainProjects, projectKey(id), data.Projects[id])
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	slotKeys := sortedMapKeys(data.Slots)
	for _, suffix := range slotKeys {
		slot := data.Slots[suffix]
		rec, err := newRecord(DomainProjects, projectRevisionPrefix+suffix, ProjectRevision{
			NodeID: slot.NodeID, RootID: slot.RootID, RootInstance: slot.RootInstance,
			ProjectID: slot.ProjectID, Revision: slot.Revision, Active: slot.Active,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	instances := make([]string, 0, len(data.RootInstances))
	for instance := range data.RootInstances {
		instances = append(instances, instance)
	}
	sort.Strings(instances)
	for _, instance := range instances {
		key, err := projectInstanceKey(instance)
		if err != nil {
			return nil, err
		}
		rec, err := newRecord(DomainProjects, key, data.RootInstances[instance])
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	for _, suffix := range slotKeys {
		slot := data.Slots[suffix]
		if !slot.Active {
			continue
		}
		rec, err := newRecord(DomainProjects, projectMappingPrefix+suffix, ProjectMapping{
			NodeID: slot.NodeID, RootID: slot.RootID, RootInstance: slot.RootInstance,
			ProjectID: slot.ProjectID, Revision: slot.Revision,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (d *ProjectsDomain) Apply(ctx context.Context, rec Record) error {
	if d == nil || d.projectMap == nil {
		return errors.New("controlsync: project map required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if rec.Domain != DomainProjects {
		return fmt.Errorf("controlsync: projects domain got %q record", rec.Domain)
	}
	if err := ValidateRecordKey(rec.Key); err != nil {
		return fmt.Errorf("controlsync: invalid project record key %q: %w", rec.Key, err)
	}
	switch {
	case strings.HasPrefix(rec.Key, projectKeyPrefix):
		return d.applyIdentity(rec)
	case strings.HasPrefix(rec.Key, projectRevisionPrefix):
		return d.applyRevision(rec)
	case strings.HasPrefix(rec.Key, projectInstancePrefix):
		return d.applyRootInstance(rec)
	case strings.HasPrefix(rec.Key, projectMappingPrefix):
		return d.applyMapping(rec)
	default:
		return fmt.Errorf("controlsync: invalid project record key %q", rec.Key)
	}
}

func (d *ProjectsDomain) applyIdentity(rec Record) error {
	id := strings.TrimPrefix(rec.Key, projectKeyPrefix)
	if err := validateProjectID(id); err != nil {
		return err
	}
	if rec.Deleted {
		return d.projectMap.mutateLocked(func(data *projectMapData) (bool, error) {
			if _, ok := data.Projects[id]; !ok {
				return false, nil
			}
			for _, slot := range data.Slots {
				if slot.ProjectID == id {
					return false, fmt.Errorf("%w: %s", ErrProjectInUse, id)
				}
			}
			for _, owner := range data.RootInstances {
				if owner.ProjectID == id {
					return false, fmt.Errorf("%w: %s", ErrProjectInUse, id)
				}
			}
			delete(data.Projects, id)
			return true, nil
		})
	}
	identity, err := decodePayload[ProjectIdentity](rec)
	if err != nil {
		return err
	}
	if identity.ProjectID != id {
		return fmt.Errorf("controlsync: project key %q does not match payload id %q", id, identity.ProjectID)
	}
	if err := validateProjectName(identity.Name); err != nil {
		return err
	}
	return d.projectMap.mutateLocked(func(data *projectMapData) (bool, error) {
		if existing, ok := data.Projects[id]; ok && existing == identity {
			return false, nil
		}
		data.Projects[id] = identity
		return true, nil
	})
}

func (d *ProjectsDomain) applyRootInstance(rec Record) error {
	encoded := strings.TrimPrefix(rec.Key, projectInstancePrefix)
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return fmt.Errorf("%w: invalid root instance key", ErrInvalidProjectRoot)
	}
	instance := string(raw)
	key, err := projectInstanceKey(instance)
	if err != nil {
		return err
	}
	if key != rec.Key {
		return fmt.Errorf("%w: non-canonical root instance key", ErrInvalidProjectRoot)
	}
	if rec.Deleted {
		return errors.New("controlsync: root instance ownership cannot be deleted")
	}
	owner, err := decodePayload[RootInstanceOwner](rec)
	if err != nil {
		return err
	}
	if owner.RootInstance != instance {
		return fmt.Errorf("controlsync: root instance key %q mismatch payload", instance)
	}
	if err := validateRootObservationParts(owner.NodeID, owner.RootID); err != nil {
		return err
	}
	if err := validateProjectID(owner.ProjectID); err != nil {
		return err
	}
	return d.projectMap.mutateLocked(func(data *projectMapData) (bool, error) {
		if existing, ok := data.RootInstances[instance]; ok {
			if existing == owner {
				return false, nil
			}
			return false, fmt.Errorf("%w: %s", ErrRootInstanceReused, instance)
		}
		if _, ok := data.Projects[owner.ProjectID]; !ok {
			return false, fmt.Errorf("%w: %s", ErrProjectNotFound, owner.ProjectID)
		}
		data.RootInstances[instance] = owner
		return true, nil
	})
}

func (d *ProjectsDomain) applyRevision(rec Record) error {
	suffix := strings.TrimPrefix(rec.Key, projectRevisionPrefix)
	nodeID, rootID, err := decodeProjectSlotSuffix(suffix)
	if err != nil {
		return err
	}
	if rec.Deleted {
		return errors.New("controlsync: project revision record cannot be deleted")
	}
	payload, err := decodePayload[ProjectRevision](rec)
	if err != nil {
		return err
	}
	if payload.NodeID != nodeID || payload.RootID != rootID {
		return fmt.Errorf("controlsync: project revision key %s/%s mismatch payload", nodeID, rootID)
	}
	if err := validateRootInstance(payload.RootInstance); err != nil {
		return err
	}
	if err := validateProjectID(payload.ProjectID); err != nil {
		return err
	}
	if payload.Revision < 1 {
		return fmt.Errorf("controlsync: invalid project revision %d", payload.Revision)
	}
	return d.projectMap.mutateLocked(func(data *projectMapData) (bool, error) {
		if _, ok := data.Projects[payload.ProjectID]; !ok {
			return false, fmt.Errorf("%w: %s", ErrProjectNotFound, payload.ProjectID)
		}
		existing, ok := data.Slots[suffix]
		if ok {
			if payload.Revision < existing.Revision {
				return false, nil
			}
			if payload.Revision == existing.Revision {
				if existingMatchesRevision(existing, payload) {
					return false, nil
				}
				return false, fmt.Errorf("%w: %s/%s rev %d", ErrProjectMappingConflict, nodeID, rootID, payload.Revision)
			}
		}
		if err := ensureRootInstanceOwner(data, nodeID, rootID, payload.RootInstance, payload.ProjectID, existing, ok); err != nil {
			return false, err
		}
		data.Slots[suffix] = ProjectSlot{
			NodeID: nodeID, RootID: rootID, RootInstance: payload.RootInstance,
			ProjectID: payload.ProjectID, Revision: payload.Revision, Active: payload.Active,
		}
		delete(data.Tombstones, suffix)
		return true, nil
	})
}

func (d *ProjectsDomain) applyMapping(rec Record) error {
	suffix := strings.TrimPrefix(rec.Key, projectMappingPrefix)
	nodeID, rootID, err := decodeProjectSlotSuffix(suffix)
	if err != nil {
		return err
	}
	if rec.Deleted {
		return d.applyMappingTombstone(suffix)
	}
	mapping, err := decodePayload[ProjectMapping](rec)
	if err != nil {
		return err
	}
	if mapping.NodeID != nodeID || mapping.RootID != rootID {
		return fmt.Errorf("controlsync: project mapping key %s/%s mismatch payload", nodeID, rootID)
	}
	if err := validateRootInstance(mapping.RootInstance); err != nil {
		return err
	}
	if err := validateProjectID(mapping.ProjectID); err != nil {
		return err
	}
	if mapping.Revision < 1 {
		return fmt.Errorf("controlsync: invalid project mapping revision %d", mapping.Revision)
	}
	return d.projectMap.mutateLocked(func(data *projectMapData) (bool, error) {
		if _, ok := data.Projects[mapping.ProjectID]; !ok {
			return false, fmt.Errorf("%w: %s", ErrProjectNotFound, mapping.ProjectID)
		}
		existing, ok := data.Slots[suffix]
		if ok {
			if mapping.Revision < existing.Revision {
				return false, nil
			}
			if mapping.Revision == existing.Revision {
				if existing.Active && existingMatchesMapping(existing, mapping) {
					return false, nil
				}
				return false, fmt.Errorf("%w: %s/%s rev %d", ErrProjectMappingConflict, nodeID, rootID, mapping.Revision)
			}
		} else if data.Tombstones[suffix] {
			return false, nil
		}
		if err := ensureRootInstanceOwner(data, nodeID, rootID, mapping.RootInstance, mapping.ProjectID, existing, ok); err != nil {
			return false, err
		}
		data.Slots[suffix] = ProjectSlot{
			NodeID: nodeID, RootID: rootID, RootInstance: mapping.RootInstance,
			ProjectID: mapping.ProjectID, Revision: mapping.Revision, Active: true,
		}
		delete(data.Tombstones, suffix)
		return true, nil
	})
}

func (d *ProjectsDomain) applyMappingTombstone(suffix string) error {
	return d.projectMap.mutateLocked(func(data *projectMapData) (bool, error) {
		slot, ok := data.Slots[suffix]
		if !ok {
			if data.Tombstones[suffix] {
				return false, nil
			}
			data.Tombstones[suffix] = true
			return true, nil
		}
		if !slot.Active {
			if data.Tombstones[suffix] {
				delete(data.Tombstones, suffix)
				return true, nil
			}
			return false, nil
		}
		slot.Active = false
		slot.Revision++
		data.Slots[suffix] = slot
		delete(data.Tombstones, suffix)
		return true, nil
	})
}

func ensureRootInstanceOwner(data *projectMapData, nodeID, rootID, instance, projectID string, slot ProjectSlot, hasSlot bool) error {
	if owner, ok := data.RootInstances[instance]; ok {
		if owner.NodeID != nodeID || owner.RootID != rootID {
			return fmt.Errorf("%w: %s belongs to %s/%s project %s", ErrRootInstanceReused, instance, owner.NodeID, owner.RootID, owner.ProjectID)
		}
		if owner.ProjectID != projectID {
			// 同插槽显式改绑已有项目时归属跟着走；但插槽已经换过根实例后，
			// 旧实例不能借更高 revision 复活。
			if !hasSlot || slot.RootInstance != instance {
				return fmt.Errorf("%w: %s is retired for %s/%s", ErrRootInstanceReused, instance, nodeID, rootID)
			}
			owner.ProjectID = projectID
			data.RootInstances[instance] = owner
		}
		return nil
	}
	data.RootInstances[instance] = RootInstanceOwner{
		RootInstance: instance, NodeID: nodeID, RootID: rootID, ProjectID: projectID,
	}
	return nil
}

func existingMatchesRevision(slot ProjectSlot, payload ProjectRevision) bool {
	return slot.NodeID == payload.NodeID && slot.RootID == payload.RootID &&
		slot.RootInstance == payload.RootInstance && slot.ProjectID == payload.ProjectID &&
		slot.Revision == payload.Revision && slot.Active == payload.Active
}

func existingMatchesMapping(slot ProjectSlot, mapping ProjectMapping) bool {
	return slot.NodeID == mapping.NodeID && slot.RootID == mapping.RootID &&
		slot.RootInstance == mapping.RootInstance && slot.ProjectID == mapping.ProjectID &&
		slot.Revision == mapping.Revision
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
