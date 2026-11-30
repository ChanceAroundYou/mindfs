package controlsync

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRelayTokenIssueVerifyRevoke(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return fixed }

	issued, err := store.IssueRelayToken(ctx, "worker-01", "worker", "worker-01", 2*time.Hour)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if !strings.HasPrefix(issued.Token, "1796") && !strings.Contains(issued.Token, ".") {
		t.Fatalf("token should carry an expiry prefix: %q", issued.Token)
	}
	if issued.Role != "worker" || issued.Name != "worker-01" || issued.InstanceID != "worker-01" {
		t.Fatalf("metadata mismatch: %+v", issued.RelayToken)
	}

	// 库里只有 hash：明文与 hash 都不出现在 sqlite 文本里。
	var stored string
	if err := store.db.QueryRowContext(ctx, `SELECT token_hash FROM relay_tokens WHERE instance_id = ?`, "worker-01").Scan(&stored); err != nil {
		t.Fatalf("read hash: %v", err)
	}
	if stored == issued.Token || stored == "" {
		t.Fatalf("stored token_hash = %q", stored)
	}

	rec, err := store.VerifyRelayToken(ctx, "worker-01", issued.Token, fixed.Add(time.Hour))
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if rec.Role != "worker" {
		t.Fatalf("role = %q", rec.Role)
	}
	if rec.LastUsedAt == nil {
		t.Fatal("last_used_at not touched")
	}
	if _, err := store.VerifyRelayToken(ctx, "worker-01", issued.Token, fixed.Add(3*time.Hour)); !errors.Is(err, ErrRelayTokenExpired) {
		t.Fatalf("expired token err = %v", err)
	}
	if _, err := store.VerifyRelayToken(ctx, "worker-01", "bogus", fixed); !errors.Is(err, ErrRelayTokenInvalid) {
		t.Fatalf("wrong token err = %v", err)
	}
	if _, err := store.VerifyRelayToken(ctx, "unknown", issued.Token, fixed); !errors.Is(err, ErrRelayTokenNotFound) {
		t.Fatalf("unknown instance err = %v", err)
	}

	ok, err := store.RevokeRelayToken(ctx, "worker-01")
	if err != nil || !ok {
		t.Fatalf("revoke = %v, %v", ok, err)
	}
	if _, err := store.VerifyRelayToken(ctx, "worker-01", issued.Token, fixed); !errors.Is(err, ErrRelayTokenRevoked) {
		t.Fatalf("revoked token err = %v", err)
	}
	listed, err := store.ListRelayTokens(ctx)
	if err != nil || len(listed) != 1 || listed[0].RevokedAt == nil {
		t.Fatalf("list = %+v, err = %v", listed, err)
	}
}

func TestRelayTokenReissueInvalidatesOld(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	first, err := store.IssueRelayToken(ctx, "edge-01", "edge", "edge-01", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.IssueRelayToken(ctx, "edge-01", "edge", "edge-01", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if first.Token == second.Token {
		t.Fatal("reissue returned the same token")
	}
	if _, err := store.VerifyRelayToken(ctx, "edge-01", first.Token, time.Now()); !errors.Is(err, ErrRelayTokenInvalid) {
		t.Fatalf("old token err = %v", err)
	}
}

func TestIssueRelayTokenRejectsRoleAndTTL(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if _, err := store.IssueRelayToken(ctx, "x", "controller", "", time.Hour); err == nil {
		t.Fatal("controller role accepted")
	}
	if _, err := store.IssueRelayToken(ctx, "x", "worker", "", 0); err == nil {
		t.Fatal("zero ttl accepted")
	}
}

func TestSetEdgeRole(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if _, err := store.ObserveEdge(ctx, "worker-01", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.SetEdgeRole(ctx, "worker-01", "worker"); err != nil {
		t.Fatal(err)
	}
	edge, err := store.EdgeByID(ctx, "worker-01")
	if err != nil || edge.Role != "worker" {
		t.Fatalf("edge = %+v, err = %v", edge, err)
	}
	if err := store.SetEdgeRole(ctx, "worker-01", "controller"); err == nil {
		t.Fatal("invalid role accepted")
	}
}
