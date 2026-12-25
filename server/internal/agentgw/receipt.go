package agentgw

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Receipts persist only hashes and HTTP outcome. A daemon crash after claim
// is intentionally indeterminate: no background replay of a side effect.
type Receipts struct{ db *sql.DB }
type Receipt struct {
	New    bool
	Status int
}

var ErrWriteConflict = errors.New("request id already bound to a different operation")

func OpenReceipts(path string) (*Receipts, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS cli_receipts(
 principal TEXT NOT NULL, request TEXT NOT NULL,digest TEXT NOT NULL,
 created INTEGER NOT NULL,status INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(principal,request)) WITHOUT ROWID;`); err != nil {
		db.Close()
		return nil, err
	}
	return &Receipts{db}, nil
}
func (s *Receipts) Close() error { return s.db.Close() }

func (s *Receipts) Claim(ctx context.Context, owner, key, digest string) (Receipt, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO cli_receipts(principal,request,digest,created) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, owner, key, digest, time.Now().Unix())
	if err != nil {
		return Receipt{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Receipt{}, err
	} else if n == 1 {
		return Receipt{New: true}, nil
	}
	var prior string
	var status int
	if err = s.db.QueryRowContext(ctx, `SELECT digest,status FROM cli_receipts WHERE principal=? AND request=?`, owner, key).Scan(&prior, &status); err != nil {
		return Receipt{}, err
	}
	if prior != digest {
		return Receipt{}, ErrWriteConflict
	}
	return Receipt{Status: status}, nil
}
func (s *Receipts) Complete(ctx context.Context, owner, key string, status int) error {
	res, err := s.db.ExecContext(ctx, `UPDATE cli_receipts SET status=? WHERE principal=? AND request=? AND status=0`, status, owner, key)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("receipt not pending")
	}
	return nil
}

type requestKey struct{}

func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestKey{}, id)
}
func requestID(ctx context.Context) string { id, _ := ctx.Value(requestKey{}).(string); return id }
