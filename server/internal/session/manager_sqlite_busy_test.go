package session

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenSessionMetaDBWaitsForExistingReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	reader, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := reader.Exec(`CREATE TABLE existing(value TEXT); INSERT INTO existing VALUES ('x')`); err != nil {
		t.Fatal(err)
	}
	tx, err := reader.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var value string
	if err := tx.QueryRow(`SELECT value FROM existing`).Scan(&value); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		db, err := openSessionMetaDB(path)
		if db != nil {
			db.Close()
		}
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("initialization returned before reader released lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("initialization did not resume")
	}
}
