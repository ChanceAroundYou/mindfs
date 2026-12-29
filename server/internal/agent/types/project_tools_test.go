package types

import "testing"

func TestProjectReviewToolClasses(t *testing.T) {
	for _, tc := range []struct {
		name        string
		read, write bool
	}{
		{"project_session_review_status", true, false},
		{"router_readonly_shell", true, false},
		{"router_shell", false, false},
		{"project_session_review", false, true},
	} {
		read, write := ProjectToolClass(tc.name)
		if read != tc.read || write != tc.write {
			t.Errorf("%s: read=%t write=%t", tc.name, read, write)
		}
	}
}
