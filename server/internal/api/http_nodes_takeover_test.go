package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/nodes"
)

func listNodes(t *testing.T, h *HTTPHandler) []nodes.NodeConnection {
	t.Helper()
	rec := httptest.NewRecorder()
	h.handleNodesList(rec, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var got []nodes.NodeConnection
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func byID(list []nodes.NodeConnection, id string) (nodes.NodeConnection, bool) {
	for _, node := range list {
		if node.ID == id {
			return node, true
		}
	}
	return nodes.NodeConnection{}, false
}

// 主控行在 nodes.json 里通常没有 role；胶囊只能靠 /health 跨源探针猜。
// 服务端必须在返回列表时补上本进程角色，且不能把进程事实写回共享节点表。
func TestNodesListStampsSelfRoleWithoutPersisting(t *testing.T) {
	h, store := nodesTestHandler(t)
	h.NodeID = "home"
	h.NodeRole = nodeinfo.RoleController
	if _, err := store.Upsert(nodes.NodeConnection{ID: "home", Name: "Home", URL: "https://home.example"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Upsert(nodes.NodeConnection{ID: "fn", Name: "fn", URL: "https://fn.example", Role: "worker"}); err != nil {
		t.Fatal(err)
	}

	got := listNodes(t, h)
	home, ok := byID(got, "home")
	if !ok || home.Role != "controller" {
		t.Fatalf("home role = %+v, want controller", home)
	}
	fn, _ := byID(got, "fn")
	if fn.Role != "worker" {
		t.Fatalf("remote role = %q, want worker unchanged", fn.Role)
	}
	persisted, _ := byID(store.List(), "home")
	if persisted.Role != "" {
		t.Fatalf("store role = %q, want empty (must not persist process identity)", persisted.Role)
	}
}

func TestNodesTakeoverEligibilityReasons(t *testing.T) {
	h, store := nodesTestHandler(t)
	h.NodeID = "home"
	h.NodeRole = nodeinfo.RoleController
	h.ControlPlaneTransfers = &fakeTransferService{canTarget: func(instanceID, role string) bool {
		return instanceID == "pc" && role == "worker"
	}}
	rows := []nodes.NodeConnection{
		{ID: "home", Name: "Home", URL: "https://home.example"},
		{ID: "pc-wsl", Name: "pc-wsl", URL: "https://pc.example", Role: "worker", InstanceID: "pc"},
		{ID: "fn", Name: "fn", URL: "https://fn.example", Role: "worker"},
		{ID: "edgebox", Name: "edgebox", URL: "https://edge.example", Role: "edge", InstanceID: "edgebox"},
		{ID: "stale", Name: "stale", URL: "https://stale.example", InstanceID: "stale"},
		{ID: "ghost", Name: "ghost", URL: "https://ghost.example", Role: "controller", InstanceID: "ghost"},
	}
	for _, row := range rows {
		if _, err := store.Upsert(row); err != nil {
			t.Fatal(err)
		}
	}

	rec := httptest.NewRecorder()
	h.handleNodeTakeoverEligibility(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/takeover-eligibility", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var got []nodeTakeoverEligibility
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	reasons := map[string]nodeTakeoverEligibility{}
	for _, item := range got {
		reasons[item.ID] = item
	}
	cases := []struct {
		id   string
		self bool
		ok   bool
		why  string
	}{
		{"home", true, false, takeoverReasonSelf},
		{"pc-wsl", false, true, ""},
		{"fn", false, false, takeoverReasonNoInstance},
		{"edgebox", false, false, takeoverReasonUnregistered},
		{"stale", false, false, takeoverReasonUnknownRole},
		{"ghost", false, false, takeoverReasonController},
	}
	for _, tc := range cases {
		item, ok := reasons[tc.id]
		if !ok {
			t.Fatalf("missing %s in %+v", tc.id, got)
		}
		if item.Self != tc.self || item.CanTakeOver != tc.ok || item.Reason != tc.why {
			t.Fatalf("%s = %+v, want self=%v ok=%v reason=%q", tc.id, item, tc.self, tc.ok, tc.why)
		}
	}
}
