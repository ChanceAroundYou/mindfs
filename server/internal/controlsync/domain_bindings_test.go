package controlsync

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestControllerBindingDomainRoundTripAndTombstone(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	source, target := bindingTestStore(t, now), bindingTestStore(t, now)
	for _, account := range []string{"u_b", "u_a"} {
		if _, err := source.ClaimBinding(ctx, bindingReq(account, "home", "inst-a", 3)); err != nil {
			t.Fatalf("claim %s: %v", account, err)
		}
	}
	domain := NewControllerBindingDomain(source)
	recs, err := domain.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot(source): %v", err)
	}
	if len(recs) != 2 || recs[0].Key != "u_a" || recs[1].Key != "u_b" {
		t.Fatalf("records = %+v", recs)
	}
	for _, rec := range recs {
		if rec.Domain != DomainControllerBinding || rec.Hash == "" {
			t.Fatalf("bad record: %+v", rec)
		}
	}
	second, err := domain.Snapshot(ctx)
	if err != nil || !sameRecordHashes(recs, second) {
		t.Fatalf("Snapshot 不稳定：%v / %v", recordKeyHashes(recs), recordKeyHashes(second))
	}

	remote := NewControllerBindingDomain(target)
	for _, rec := range recs {
		if err := remote.Apply(ctx, rec); err != nil {
			t.Fatalf("Apply(%s): %v", rec.Key, err)
		}
		// 冗余应用同一条不得改变 hash（也不得触发 claim 冲突）。
		if err := remote.Apply(ctx, rec); err != nil {
			t.Fatalf("re-Apply(%s): %v", rec.Key, err)
		}
	}
	back, err := remote.Snapshot(ctx)
	if err != nil || !sameRecordHashes(recs, back) {
		t.Fatalf("往返 hash 不一致：%v vs %v", recordKeyHashes(recs), recordKeyHashes(back))
	}

	dead := recs[0]
	dead.Deleted, dead.Payload = true, nil
	// 租约还有效时墓碑必须被拒；域 Apply 不能绕过 DeleteBinding 的约束。
	if err := remote.Apply(ctx, dead); !errors.Is(err, ErrBindingLeaseActive) {
		t.Fatalf("Apply tombstone on live lease = %v", err)
	}
	target.SetClock(func() time.Time { return now.Add(25 * time.Hour) })
	if err := remote.Apply(ctx, dead); err != nil {
		t.Fatalf("Apply tombstone: %v", err)
	}
	back, err = remote.Snapshot(ctx)
	if err != nil || len(back) != 1 || back[0].Key != "u_b" {
		t.Fatalf("墓碑后 records = %+v, err=%v", back, err)
	}
}

func TestControllerBindingDomainRejectsMismatchedAccount(t *testing.T) {
	ctx := context.Background()
	store := bindingTestStore(t, time.Now())
	domain := NewControllerBindingDomain(store)
	b := Binding{AccountID: "u_other", ControllerID: "home", ControllerInstanceID: "inst", Generation: 1}
	rec, err := newRecord(DomainControllerBinding, "u_a", b)
	if err != nil {
		t.Fatalf("newRecord: %v", err)
	}
	if err := domain.Apply(ctx, rec); err == nil {
		t.Fatal("key 与载荷账户不一致却被接受")
	}
	if list, err := store.ListBindings(ctx); err != nil || len(list) != 0 {
		t.Fatalf("被拒记录落库了：%+v %v", list, err)
	}
}
