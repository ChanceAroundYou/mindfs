package sessionipc

import "testing"

func TestIndependentLogin(t *testing.T) {
	for _, tc := range []struct {
		peer, session, daemon string
		ok                    bool
	}{
		{"1000", "23", "4294967295", true}, {"1000", "23", "23", false}, {"1000", "23", "12", false},
		{"1001", "23", "4294967295", false}, {"1000", "4294967295", "4294967295", false},
		{"1000", "", "4294967295", false}, {"1000", "23", "", false},
	} {
		if independentLogin(1000, tc.peer, tc.session, tc.daemon) != tc.ok {
			t.Fatalf("bad OS login decision for %+v", tc)
		}
	}
}
