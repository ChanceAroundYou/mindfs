package mindfs

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var testTemplates = struct {
	sync.Mutex
	images map[string][]byte
}{images: make(map[string][]byte)}

// RegisterMigratedTestDB snapshots a closed, checkpointed template built by
// TestMain. A path from the environment alone cannot establish schema freshness:
// legacy migration tests intentionally supply older files.
func RegisterMigratedTestDB(path string) (func(), error) {
	image, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	testTemplates.Lock()
	defer testTemplates.Unlock()
	testTemplates.images[path] = image
	return func() {
		testTemplates.Lock()
		defer testTemplates.Unlock()
		delete(testTemplates.images, path)
	}, nil
}

// Only a fresh copy in the template's private test directory can skip migration.
// Serialize the copy so another test opener cannot see a partially written file.
func seedTaskDBFromTemplate(dst, tpl string) (bool, error) {
	testTemplates.Lock()
	defer testTemplates.Unlock()
	if _, err := os.Stat(dst); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	data, ready := testTemplates.images[tpl]
	if !ready {
		var err error
		data, err = os.ReadFile(tpl)
		if err != nil {
			return false, fmt.Errorf("read mindfs test db template %q: %w", tpl, err)
		}
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if os.IsExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(dst)
		return false, fmt.Errorf("seed mindfs test db %q: %w", dst, err)
	}
	return ready && filepath.Dir(filepath.Dir(tpl)) == os.Getenv(TestTaskDBDirEnv), nil
}
