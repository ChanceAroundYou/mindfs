package controlsync

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ControllerBindingDomain 把 controller_bindings 表翻成控制面记录。
//
// 一个账户一条记录：key 直接是 account_id，载荷是 Binding 的规范化 JSON。
// Apply 走 UpsertBinding 原样落地 —— 远端同步过来的绑定是事实，不能再拿本地
// claim 规则裁决一遍，否则两边各按自己的旧记录拒绝对方，副本永远追不平。
type ControllerBindingDomain struct {
	store bindingStore
}

func NewControllerBindingDomain(store *Store) *ControllerBindingDomain {
	if store == nil {
		return &ControllerBindingDomain{}
	}
	return &ControllerBindingDomain{store: store}
}

func (d *ControllerBindingDomain) Name() string { return DomainControllerBinding }

func (d *ControllerBindingDomain) Snapshot(ctx context.Context) ([]Record, error) {
	if d == nil || d.store == nil {
		return nil, errors.New("controlsync: controller binding store required")
	}
	bindings, err := d.store.ListBindings(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(bindings))
	for _, b := range sortedBindings(bindings) {
		key := strings.TrimSpace(b.AccountID)
		if !accountKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("controlsync: unusable binding account id %q", b.AccountID)
		}
		rec, err := newRecord(DomainControllerBinding, key, b)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

func (d *ControllerBindingDomain) Apply(ctx context.Context, rec Record) error {
	if d == nil || d.store == nil {
		return errors.New("controlsync: controller binding store required")
	}
	if rec.Domain != DomainControllerBinding {
		return fmt.Errorf("controlsync: controller binding domain got %q record", rec.Domain)
	}
	key := strings.TrimSpace(rec.Key)
	if !accountKeyPattern.MatchString(key) {
		return fmt.Errorf("controlsync: invalid binding account id %q", rec.Key)
	}
	if rec.Deleted {
		return d.store.DeleteBinding(ctx, key)
	}
	b, err := decodePayload[Binding](rec)
	if err != nil {
		return err
	}
	// key 与载荷里的账户必须一致：两条不同 key 指向同一个 account_id 会让
	// 「这台机器绑了谁」随同步顺序变化。
	if id := strings.TrimSpace(b.AccountID); id != "" && id != key {
		return fmt.Errorf("controlsync: binding key %q does not match payload account %q", key, id)
	}
	b.AccountID = key
	return d.store.UpsertBinding(ctx, b)
}
