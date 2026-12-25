package controlsync

import (
	"context"
	"fmt"
	"sort"
)

// RegisterRoot 记录节点观察到的一个项目根。新根先作为独立项目；同名/同路径不触发合并。
// 同一活动根重复上报幂等；同一 (node, root) 出现新根实例视为根重建，分配新 project_id。
func (m *ProjectMap) RegisterRoot(obs RootObservation) (ProjectRef, error) {
	if err := validateRootObservation(obs); err != nil {
		return ProjectRef{}, err
	}
	suffix, err := projectSlotSuffix(obs.NodeID, obs.RootID)
	if err != nil {
		return ProjectRef{}, err
	}
	var out ProjectRef
	err = m.mutateLocked(func(data *projectMapData) (bool, error) {
		if slot, ok := data.Slots[suffix]; ok {
			if slot.RootInstance == obs.RootInstance {
				if !slot.Active {
					return false, fmt.Errorf("%w: unbound root %s/%s requires explicit bind", ErrRootInstanceReused, obs.NodeID, obs.RootID)
				}
				out = refFromSlot(slot)
				return false, nil
			}
			// 根实例变了：这是根重建，不复用旧项目，也不覆盖旧根实例归属。
		}
		if owner, exists := data.RootInstances[obs.RootInstance]; exists {
			return false, fmt.Errorf("%w: %s already belongs to %s/%s project %s",
				ErrRootInstanceReused, obs.RootInstance, owner.NodeID, owner.RootID, owner.ProjectID)
		}
		projectID := allocateProjectID(obs.NodeID, obs.RootID, obs.RootInstance)
		if _, exists := data.Projects[projectID]; exists {
			return false, fmt.Errorf("%w: project id %q already exists", ErrProjectMappingConflict, projectID)
		}
		revision := int64(1)
		if slot, ok := data.Slots[suffix]; ok {
			revision = slot.Revision + 1
		}
		slot := ProjectSlot{
			NodeID: obs.NodeID, RootID: obs.RootID, RootInstance: obs.RootInstance,
			ProjectID: projectID, Revision: revision, Active: true,
		}
		data.Projects[projectID] = ProjectIdentity{ProjectID: projectID, Name: projectDisplayName(obs)}
		data.Slots[suffix] = slot
		data.RootInstances[obs.RootInstance] = RootInstanceOwner{
			RootInstance: obs.RootInstance, NodeID: obs.NodeID, RootID: obs.RootID, ProjectID: projectID,
		}
		delete(data.Tombstones, suffix)
		out = refFromSlot(slot)
		return true, nil
	})
	if err != nil {
		return ProjectRef{}, err
	}
	return out, nil
}

// Bind 显式把根实例关联到已有项目。关联涉及权限变化，调用方必须先审批；这里只记映射。
func (m *ProjectMap) Bind(req BindRequest) (ProjectRef, error) {
	if err := validateRootObservationParts(req.NodeID, req.RootID); err != nil {
		return ProjectRef{}, err
	}
	if err := validateRootInstance(req.RootInstance); err != nil {
		return ProjectRef{}, err
	}
	if err := validateProjectID(req.ProjectID); err != nil {
		return ProjectRef{}, err
	}
	suffix, err := projectSlotSuffix(req.NodeID, req.RootID)
	if err != nil {
		return ProjectRef{}, err
	}
	var out ProjectRef
	err = m.mutateLocked(func(data *projectMapData) (bool, error) {
		if _, ok := data.Projects[req.ProjectID]; !ok {
			return false, fmt.Errorf("%w: %s", ErrProjectNotFound, req.ProjectID)
		}
		existing, ok := data.Slots[suffix]
		if ok && existing.Active && existing.ProjectID == req.ProjectID && existing.RootInstance == req.RootInstance {
			out = refFromSlot(existing)
			return false, nil
		}
		if owner, exists := data.RootInstances[req.RootInstance]; exists {
			if owner.NodeID != req.NodeID || owner.RootID != req.RootID {
				return false, fmt.Errorf("%w: %s belongs to %s/%s", ErrRootInstanceReused, req.RootInstance, owner.NodeID, owner.RootID)
			}
			// 同一插槽显式改绑已有项目是允许的；但插槽已经换过根实例时，
			// 旧根实例不能借 Bind 复活（根重建后旧实例已退休）。
			if !ok || existing.RootInstance != req.RootInstance {
				return false, fmt.Errorf("%w: %s is retired for %s/%s", ErrRootInstanceReused, req.RootInstance, req.NodeID, req.RootID)
			}
		}
		revision := int64(1)
		if ok {
			revision = existing.Revision + 1
		}
		slot := ProjectSlot{
			NodeID: req.NodeID, RootID: req.RootID, RootInstance: req.RootInstance,
			ProjectID: req.ProjectID, Revision: revision, Active: true,
		}
		data.Slots[suffix] = slot
		data.RootInstances[req.RootInstance] = RootInstanceOwner{
			RootInstance: req.RootInstance, NodeID: req.NodeID, RootID: req.RootID, ProjectID: req.ProjectID,
		}
		delete(data.Tombstones, suffix)
		out = refFromSlot(slot)
		return true, nil
	})
	if err != nil {
		return ProjectRef{}, err
	}
	return out, nil
}

// Unbind 解除活动映射并推进修订；返回被退休的引用。旧版本记录不能再把它复活。
func (m *ProjectMap) Unbind(nodeID, rootID string) (ProjectRef, error) {
	if err := validateRootObservationParts(nodeID, rootID); err != nil {
		return ProjectRef{}, err
	}
	suffix, err := projectSlotSuffix(nodeID, rootID)
	if err != nil {
		return ProjectRef{}, err
	}
	var out ProjectRef
	err = m.mutateLocked(func(data *projectMapData) (bool, error) {
		slot, ok := data.Slots[suffix]
		if !ok {
			return false, fmt.Errorf("%w: %s/%s", ErrProjectNotFound, nodeID, rootID)
		}
		if !slot.Active {
			out = refFromSlot(slot)
			return false, nil
		}
		slot.Active = false
		slot.Revision++
		data.Slots[suffix] = slot
		out = refFromSlot(slot)
		return true, nil
	})
	if err != nil {
		return ProjectRef{}, err
	}
	return out, nil
}

// Resolve 返回当前活动映射的引用；已解绑或从未登记返回 ok=false。
func (m *ProjectMap) Resolve(nodeID, rootID string) (ProjectRef, bool, error) {
	if err := validateRootObservationParts(nodeID, rootID); err != nil {
		return ProjectRef{}, false, err
	}
	suffix, err := projectSlotSuffix(nodeID, rootID)
	if err != nil {
		return ProjectRef{}, false, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	slot, ok := m.data.Slots[suffix]
	if !ok || !slot.Active {
		return ProjectRef{}, false, nil
	}
	return refFromSlot(slot), true, nil
}

// VerifyRef 核对下游手里的项目引用：修订必须仍是活动版本，项目与根实例必须匹配。
// 引用只用于身份核对，不是权限判断。
func (m *ProjectMap) VerifyRef(ref ProjectRef) error {
	if err := validateRootObservationParts(ref.NodeID, ref.RootID); err != nil {
		return ErrProjectRefMismatch
	}
	suffix, err := projectSlotSuffix(ref.NodeID, ref.RootID)
	if err != nil {
		return ErrProjectRefMismatch
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	slot, ok := m.data.Slots[suffix]
	if !ok || !slot.Active || ref.Revision <= 0 || slot.Revision != ref.Revision {
		return ErrProjectRefStale
	}
	if slot.ProjectID != ref.ProjectID || slot.RootInstance != ref.RootInstance {
		return ErrProjectRefMismatch
	}
	return nil
}

// Candidates 只展示同名项目的其他活动根，供人工判断；绝不自动合并或授予访问。
func (m *ProjectMap) Candidates(obs RootObservation) ([]ProjectRef, error) {
	if err := validateRootObservationParts(obs.NodeID, obs.RootID); err != nil {
		return nil, err
	}
	want := projectDisplayName(obs)
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []ProjectRef
	for _, slot := range m.data.Slots {
		if !slot.Active || (slot.NodeID == obs.NodeID && slot.RootID == obs.RootID) {
			continue
		}
		identity, ok := m.data.Projects[slot.ProjectID]
		if !ok || identity.Name != want {
			continue
		}
		out = append(out, refFromSlot(slot))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].NodeID != out[j].NodeID {
			return out[i].NodeID < out[j].NodeID
		}
		return out[i].RootID < out[j].RootID
	})
	return out, nil
}

func (m *ProjectMap) snapshotState(ctx context.Context) (projectMapData, error) {
	if err := ctx.Err(); err != nil {
		return projectMapData{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.data.clone(), nil
}

func refFromSlot(slot ProjectSlot) ProjectRef {
	return ProjectRef{
		ProjectID: slot.ProjectID, NodeID: slot.NodeID, RootID: slot.RootID,
		RootInstance: slot.RootInstance, Revision: slot.Revision,
	}
}

// HasProjectHistory 将未接入的根与解除过绑定的根区分开。后者不能回退到
// 接入 Project Router 前的本机聊天委托。无效引用按已有治理记录处理。
func (m *ProjectMap) HasProjectHistory(nodeID, rootID string) bool {
	if m == nil || validateRootObservationParts(nodeID, rootID) != nil {
		return true
	}
	key, err := projectSlotSuffix(nodeID, rootID)
	if err != nil {
		return true
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, found := m.data.Slots[key]
	return found
}
