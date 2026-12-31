package api

import (
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
)

func TestProjectPeerReviewCommandIsolation(t *testing.T) {
	c := projectPeerCommand{Action: agentgw.ActionProjectRouterStatus, Review: &projectPeerReview{Operation: "snapshot", Session: "s"}}
	if !c.validAction() {
		t.Fatal("snapshot rejected")
	}
	c.Read = &projectPeerRead{View: "detail"}
	if c.validAction() {
		t.Fatal("review mixed with read")
	}
	c.Read = nil
	c.Review = &projectPeerReview{Operation: "reply", Session: "s", RequestID: "r", Reply: "response"}
	if !c.validAction() {
		t.Fatal("reply rejected")
	}
	c.Review.Input = "request"
	if c.validAction() {
		t.Fatal("reply mixed with input")
	}
	c.Review.Input = ""
	c.Action = agentgw.ActionTaskMessage
	if c.validAction() {
		t.Fatal("review used generic task action")
	}
}

func TestProjectReviewProofBindsExecutionAndProject(t *testing.T) {
	origin := controlsync.ProjectRef{ProjectID: "p", NodeID: "a", RootID: "a-root", RootInstance: "a-inst", Revision: 1}
	target := controlsync.ProjectRef{ProjectID: "p", NodeID: "b", RootID: "b-root", RootInstance: "b-inst", Revision: 2}
	route := &mindfs.ProjectSessionReviewRemoteRoute{OriginRef: origin, TargetRef: target, OwnerID: "owner", MainSessionKey: "main", MessageType: "user", OriginalDialogMessageID: "dialog", InboxRequestID: "inbox"}
	row := mindfs.ProjectSessionReview{RequestID: "r", AccountID: "u", ProjectID: "p", SessionKey: "s", TaskID: "t", WorkerRunID: "run", WorkerNodeID: "row", ExecutionGen: 4, BindingVersion: 8, InputHash: "hash", RemoteRoute: route}
	proof := mindfs.ProjectSessionReviewDeliveryProof{RequestID: "r", AccountID: "u", NodeID: "b", RootID: "b-root", ProjectID: "p", ProjectRootInstance: "b-inst", ProjectRevision: 2, SessionKey: "s", TaskID: "t", WorkerRunID: "run", WorkerNodeID: "row", ExecutionGen: 4, BindingVersion: 8, InputHash: "hash", RemoteRoute: route}
	if !mindfs.ReviewDeliveryMatches(row, proof) {
		t.Fatal("valid proof rejected")
	}
	cases := []func(*mindfs.ProjectSessionReviewDeliveryProof){func(p *mindfs.ProjectSessionReviewDeliveryProof) { p.ExecutionGen++ }, func(p *mindfs.ProjectSessionReviewDeliveryProof) { p.WorkerNodeID = "b" }, func(p *mindfs.ProjectSessionReviewDeliveryProof) { p.AccountID = "other" }, func(p *mindfs.ProjectSessionReviewDeliveryProof) { p.RootID = "other" }, func(p *mindfs.ProjectSessionReviewDeliveryProof) { p.InputHash = "other" }}
	for i, mutate := range cases {
		p := proof
		mutate(&p)
		if mindfs.ReviewDeliveryMatches(row, p) {
			t.Fatalf("accepted forged proof %d", i)
		}
	}
}
