package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"mindfs/server/internal/fs"
)

// HasActiveSessionWakeOnDisk reads an existing database without initializing a
// session manager, migrating its schema or creating a database for an empty root.
func HasActiveSessionWakeOnDisk(ctx context.Context, root fs.RootInfo, userID string) (bool, error) {
	meta := root.MetaDir()
	if meta == "" || userID == "" {
		return false, nil
	}
	path := filepath.Join(meta, filepath.FromSlash(sessionDBPath))
	linked, ok, err := readSessionDBLink(path + sessionDBLinkExt)
	if err != nil {
		return false, err
	}
	if ok {
		path = linked
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) && !ok {
			return false, nil
		}
		return false, err
	}
	uri := sessionWakeReadOnlyURI(path)
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return false, err
	}
	defer db.Close()
	var exists int
	if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='session_wakes')`).Scan(&exists); err != nil {
		return false, fmt.Errorf("inspect wake database: %w", err)
	}
	if exists == 0 {
		return false, nil
	}
	err = db.QueryRowContext(ctx, `SELECT 1 FROM session_wakes WHERE user_id=? AND status IN ('waiting','submitted') LIMIT 1`, userID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect session wakes: %w", err)
	}
	return true, nil
}

// SQLite accepts drive paths in file:///C:/ form, and UNC paths as
// file:////server/share. Escaping through url.URL also preserves spaces and #.
func sessionWakeReadOnlyURI(path string) string {
	if (len(path) >= 3 && path[1] == ':' && (path[2] == '\\' || path[2] == '/')) || strings.HasPrefix(path, `\\`) {
		path = strings.ReplaceAll(path, `\`, `/`)
		if len(path) >= 2 && path[1] == ':' {
			path = "/" + path
		}
	} else {
		path = filepath.ToSlash(path)
	}
	return (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout%285000%29"}).String()
}
