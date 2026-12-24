package app

import (
	"fmt"
	"net/http"
	"testing"

	"mindfs/server/internal/actionclass"
)

// 1bc 红测：委托已撤销时，即使源端此前已完成在线授权并签发许可，目标端
// /api/tasks/{id}/start 也必须拒绝且零新增启动；测试全走生产 NewHTTPHandler
// 装配与生产许可台账，不新建测试 Gate。
func TestLCTargetStartRevokedMandateLaunchesZero(t *testing.T) {
	t.Run("revoked before request", func(t *testing.T) {
		f := newLifecycleCrossNodeFixture(t)
		if _, err := f.owners.RevokeWorkMandate(
			f.refB.ProjectID, "acct-1", string(actionclass.RoleChat), "", "sess-chat",
		); err != nil {
			t.Fatalf("revoke mandate: %v", err)
		}
		rec := f.start("act-revoked-before")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("revoked before request status = %d, want 403: %s", rec.Code, rec.Body.String())
		}
		if got := f.targetLaunchCount(); got != 0 {
			t.Fatalf("target launches = %d, want 0", got)
		}
		if r, ok := f.findRecord("act-revoked-before"); ok && r.LaunchCount != 0 {
			t.Fatalf("grant launch count = %d, want 0", r.LaunchCount)
		}
	})

	t.Run("revoked after controller authorization before target start", func(t *testing.T) {
		f := newLifecycleCrossNodeFixture(t)
		invoked := false
		f.setBeforeStart(func(actionID string) error {
			invoked = true
			if actionID != "act-revoked-stale" {
				return fmt.Errorf("unexpected action id: %s", actionID)
			}
			_, err := f.owners.RevokeWorkMandate(
				f.refB.ProjectID, "acct-1", string(actionclass.RoleChat), "", "sess-chat",
			)
			return err
		})
		rec := f.start("act-revoked-stale")
		if err := f.takeHookErr(); err != nil {
			t.Fatalf("target start hook: %v", err)
		}
		if !invoked {
			t.Fatal("target start entry was not reached; revoked request never hit /api/tasks/{id}/start")
		}
		if rec.Code != http.StatusForbidden {
			t.Fatalf("revoked stale authorization status = %d, want 403: %s", rec.Code, rec.Body.String())
		}
		if got := f.targetLaunchCount(); got != 0 {
			t.Fatalf("target launches after revocation = %d, want 0", got)
		}
		got, ok := f.findRecord("act-revoked-stale")
		if !ok {
			t.Fatal("production grant record missing for revoked request")
		}
		if got.LaunchCount != 0 || got.LaunchAttempted || got.State == actionclass.GrantInFlight {
			t.Fatalf("revoked request launched: count=%d attempted=%v state=%s", got.LaunchCount, got.LaunchAttempted, got.State)
		}
	})
}

// 有效授权对照：同一生产装配下恰好启动一次，重放不新增启动。
func TestLCTargetStartValidMandateLaunchesOnce(t *testing.T) {
	f := newLifecycleCrossNodeFixture(t)
	rec := f.start("act-valid-contrast")
	if rec.Code != http.StatusOK {
		t.Fatalf("valid start status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := f.targetLaunchCount(); got != 1 {
		t.Fatalf("target launches = %d, want 1", got)
	}
	got, ok := f.findRecord("act-valid-contrast")
	if !ok {
		t.Fatal("production grant record missing for valid start")
	}
	if got.LaunchCount != 1 || got.State != actionclass.GrantInFlight || !got.LaunchAttempted {
		t.Fatalf("grant state after valid start: count=%d state=%s attempted=%v", got.LaunchCount, got.State, got.LaunchAttempted)
	}
	replay := f.start("act-valid-contrast")
	if replay.Code < http.StatusBadRequest {
		t.Fatalf("replay status = %d, want 4xx: %s", replay.Code, replay.Body.String())
	}
	if after := f.targetLaunchCount(); after != 1 {
		t.Fatalf("target launches after replay = %d, want 1", after)
	}
}
