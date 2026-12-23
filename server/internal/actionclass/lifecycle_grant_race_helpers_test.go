package actionclass

import (
	"context"
	"sync"
	"testing"
)

type fakeLauncher struct {
	mu            sync.Mutex
	launches      int
	launchedIDs   []string
	stops         int
	launchErr     error
	stopErr       error
	probeState    ProcessState
	launchStarted chan struct{}
	launchRelease chan struct{}
}

func (f *fakeLauncher) Launch(_ context.Context, actionID string, _ GrantRequest) (LaunchResult, error) {
	if f.launchStarted != nil {
		close(f.launchStarted)
	}
	if f.launchRelease != nil {
		<-f.launchRelease
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.launchErr != nil {
		return LaunchResult{}, f.launchErr
	}
	f.launches++
	f.launchedIDs = append(f.launchedIDs, actionID)
	return LaunchResult{ProcessID: "proc-" + actionID, Started: true}, nil
}

func (f *fakeLauncher) Stop(context.Context, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	if f.stopErr != nil {
		return false, f.stopErr
	}
	return true, nil
}

func (f *fakeLauncher) Probe(context.Context, string) (ProcessState, error) {
	if f.probeState == "" {
		return ProcessRunning, nil
	}
	return f.probeState, nil
}

func (f *fakeLauncher) Launches() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.launches
}

func (f *fakeLauncher) Stops() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stops
}

func grantRequest(actionID, taskID, resource, connID, instance string) GrantRequest {
	return GrantRequest{
		ActionID: actionID, TaskID: taskID, ProjectID: "proj_a", TargetNode: "nodeB",
		RootID: "rootB", RootInstance: "instB1", Resource: resource, ParamsDigest: "digest-1",
		ConnectionID: connID, ExecutionInstance: instance,
		MandateGeneration: 2, DecisionVersion: 7, RequiresApproval: true,
	}
}

func grantDecision(req GrantRequest) GrantDecision {
	return GrantDecision{
		DecisionVersion: req.DecisionVersion, MandateGeneration: req.MandateGeneration,
		MandateValid: true, ApprovalValid: true, TargetNode: req.TargetNode,
		ExecutionInstance: req.ExecutionInstance, ConnectionID: req.ConnectionID,
	}
}

func grantConn(req GrantRequest) TargetConnection {
	return TargetConnection{ID: req.ConnectionID, Instance: req.ExecutionInstance, TargetNode: req.TargetNode, Connected: true}
}

func mustPrepareGrant(t *testing.T, engine *GrantEngine, req GrantRequest) GrantRecord {
	t.Helper()
	rec, err := engine.Prepare(context.Background(), req)
	if err != nil {
		t.Fatalf("prepare %s: %v", req.ActionID, err)
	}
	if rec.State != GrantPrepared {
		t.Fatalf("prepare state = %s", rec.State)
	}
	return rec
}

func mustGrant(t *testing.T, engine *GrantEngine, req GrantRequest) ExecutionPermit {
	t.Helper()
	permit, err := engine.CommitGrant(context.Background(), req.ActionID, grantDecision(req))
	if err != nil {
		t.Fatalf("commit grant %s: %v", req.ActionID, err)
	}
	if !permit.Granted || permit.ActionID != req.ActionID {
		t.Fatalf("bad permit: %+v", permit)
	}
	return permit
}
