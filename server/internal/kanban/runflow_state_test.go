package kanban

import "testing"

func TestRunflowStateProjection(t *testing.T) {
	for _, tc := range []struct {
		states  []string
		stopped bool
		want    string
	}{
		{nil, false, "pending"}, {[]string{"pending"}, false, "pending"}, {[]string{"skipped", "pending"}, false, "running"},
		{[]string{"success", "skipped"}, false, "success"}, {[]string{"skipped"}, false, "success"},
		{[]string{"success", "cancelled"}, false, "pending"}, {[]string{"success", ""}, false, "pending"},
		{[]string{"pending", "fail"}, false, "fail"}, {[]string{"fail", "running"}, false, "running"},
		{[]string{"running", "fail"}, true, "cancelled"},
	} {
		if got := deriveRunflowStatus(tc.states, tc.stopped); got != tc.want {
			t.Errorf("%v stopped=%v: got %q want %q", tc.states, tc.stopped, got, tc.want)
		}
	}
}

func TestNodeResumeRequiresIntent(t *testing.T) {
	for _, tc := range []struct {
		state                     string
		reopen, restore, selected bool
		want                      string
	}{
		{"pending", false, false, true, "pending"}, {"running", false, false, true, "running"}, {"fail", false, false, true, "pending"},
		{"success", false, false, true, ""}, {"success", true, false, true, "pending"}, {"cancelled", true, false, true, ""}, {"cancelled", false, true, true, "pending"},
		{"skipped", false, false, false, ""}, {"skipped", false, false, true, "pending"}, {"fail", false, false, false, ""}, {"invalid", false, false, true, ""},
	} {
		got, err := resumeNodeState(tc.state, tc.reopen, tc.restore, tc.selected)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("%+v: got %s, %v", tc, got, err)
		}
	}
}
