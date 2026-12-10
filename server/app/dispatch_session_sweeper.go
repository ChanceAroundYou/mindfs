package app

import (
	"context"
	"log"
	"time"

	"mindfs/server/internal/api"
	"mindfs/server/internal/dispatchjob"
	"mindfs/server/internal/session"
)

// Dispatch sessions are hidden one-shot transcripts. They must outlive the job
// long enough to inspect a receipt, then disappear; dispatchjob.DefaultTTL is
// the same window a completed job stays queryable.
const (
	dispatchSessionTTL        = dispatchjob.DefaultTTL
	dispatchSessionSweep      = 5 * time.Minute
	dispatchSessionSweepFirst = 1 * time.Minute
)

// startDispatchSessionSweeper reclaims hidden TypeDispatch sessions. A sweep is
// skipped entirely while any turn is active on this node: the per-session agent
// key is not part of the session row, and deleting a transcript mid-turn would
// truncate it. Cleanup retries on the next tick.
func startDispatchSessionSweeper(ctx context.Context, appCtx *api.AppContext) {
	if appCtx == nil {
		return
	}
	go func() {
		timer := time.NewTimer(dispatchSessionSweepFirst)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				sweepDispatchSessions(ctx, appCtx)
				timer.Reset(dispatchSessionSweep)
			}
		}
	}()
}

func sweepDispatchSessions(ctx context.Context, appCtx *api.AppContext) {
	sweepDispatchSessionsBefore(ctx, appCtx, time.Now().Add(-dispatchSessionTTL))
}

func sweepDispatchSessionsBefore(ctx context.Context, appCtx *api.AppContext, cutoff time.Time) {
	if appCtx == nil || appCtx.Dirs == nil {
		return
	}
	if appCtx.Agents != nil && appCtx.Agents.HasAnyActiveUse() {
		return
	}
	for _, root := range appCtx.Dirs.List() {
		manager, err := appCtx.GetSessionManager(root.ID)
		if err != nil || manager == nil {
			continue
		}
		purged, err := manager.PurgeByTypeBefore(ctx, session.TypeDispatch, cutoff, nil)
		if err != nil {
			log.Printf("[dispatch/ttl] purge root=%s err=%v (purged=%d)", root.ID, err, len(purged))
			continue
		}
		if len(purged) > 0 {
			log.Printf("[dispatch/ttl] purged root=%s sessions=%d", root.ID, len(purged))
		}
	}
}
