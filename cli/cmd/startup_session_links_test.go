package main

import "testing"

func TestRemoteSessionLinksStartupConfig(t *testing.T) {
	writeConfig(t, `{"role":"worker","remote_session_links":[{"user_id":"acct","from_node_id":"home","from_root":"src","from_session":"a","to_node_id":"fn-id","to_root":"dst","to_session":"b","expires_at":"2030-01-01T00:00:00Z"}]}`)
	cfg, err := loadStartupConfig("")
	if err != nil || len(cfg.SessionLinks) != 1 || cfg.SessionLinks[0].FromNodeID != "home" || cfg.SessionLinks[0].ToNodeID != "fn-id" {
		t.Fatalf("remote link missing: %v", err)
	}
}
func TestRemoteSessionLinkCannotBecomeLocal(t *testing.T) {
	writeConfig(t, `{"role":"worker","remote_session_links":[{"user_id":"acct","from_root":"src","from_session":"a","to_root":"dst","to_session":"b"}]}`)
	cfg, err := loadStartupConfig("")
	if err == nil && len(cfg.SessionLinks) > 0 {
		t.Fatal("remote link became local without nodes")
	}
}

func TestProjectSessionLinkStartupConfig(t *testing.T) {
	writeConfig(t, `{"role":"controller","project_session_links":[
 {"user_id":"acct","from_root":"source","from_session":"a","to_root":"dest","to_session":"b","from_project":{"node_id":"home","root_id":"source","root_instance":"r1","project_id":"p1","revision":1},"expires_at":"2030-01-01T00:00:00Z"},
 {"user_id":"acct","from_root":"source","from_session":"a","to_root":"dest","to_session":"b","expires_at":"2030-01-01T00:00:00Z"},
 {"user_id":"acct","from_root":"source","from_session":"a","to_root":"dest","to_session":"b","from_project":{"node_id":"home","root_id":"source","root_instance":"r1","project_id":"p1","revision":1}}
 ]}`)
	cfg, err := loadStartupConfig("")
	if err != nil || len(cfg.SessionLinks) != 1 {
		t.Fatalf("want exactly one bound, expiring link: %v, %v", cfg.SessionLinks, err)
	}
}
