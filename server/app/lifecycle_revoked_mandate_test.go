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

func TestLCCrossNodeReconnect(t *testing.T) {
	for _, phase := range []string{"prepare", "commit"} {
		t.Run(phase, func(t *testing.T) {
			f := newLifecycleCrossNodeFixture(t)
			f.closeOn = "/api/lifecycle/grants/" + phase
			r := f.start("old")
			old, ok := f.findRecord("old")
			if !ok || (old.Permit != nil) != (phase == "commit") || r.Code < 400 || old.LaunchAttempted || f.targetLaunchCount() != 0 {
				t.Fatalf("old permit after reconnect: status=%d record=%+v %s", r.Code, old, r.Body.String())
			}
			f.closeOn = ""
			if r = f.start("fresh"); r.Code != 200 || f.targetLaunchCount() != 1 {
				t.Fatalf("fresh request: %d %s", r.Code, r.Body.String())
			}
			fresh, ok := f.findRecord("fresh")
			if !ok || fresh.ConnectionID == old.ConnectionID || fresh.ProcessID == "" {
				t.Fatal("connection identity reused")
			}
		})
	}
}

func TestLCCrossNodePrimaryUnavailable(t *testing.T) {
	f := newLifecycleCrossNodeFixture(t)
	f.setBeforeStart(func(string) error { f.primary.Close(); return nil })
	r := f.start("offline")
	if rec, ok := f.findRecord("offline"); !ok || rec.Permit == nil || rec.LaunchAttempted || r.Code < 400 || f.targetLaunchCount() != 0 {
		t.Fatalf("offline: %d %+v", r.Code, rec)
	}
}

func TestLCCrossNodeNoWork(t *testing.T) {
	f := newLifecycleFixture(t, false)
	r := f.start("empty")
	if rec, ok := f.findRecord("empty"); !ok || rec.Permit == nil || rec.LaunchCount != 0 || r.Code < 400 || f.targetLaunchCount() != 0 {
		t.Fatalf("empty: %d %+v", r.Code, rec)
	}
}

func TestLCCrossNodeMissingPermit(t *testing.T) {
	f := newLifecycleCrossNodeFixture(t)
	r := f.targetRequest("POST", "/api/tasks/"+f.taskB+"/start?root="+f.rootB.ID, `{"root_id":"`+f.rootB.ID+`"}`, map[string]string{"X-MindFS-Node-Token": f.nodeToken, "X-MindFS-Origin-Node": "home"})
	if r.Code != 403 {
		t.Fatalf("missing permit: %d", r.Code)
	}
}
