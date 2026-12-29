package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"sync"
	"time"

	"mindfs/server/internal/api/usecase"
)

// Each account owns its transfers. Keep the final receipt for the same retry
// window as unfinished data, including when the response connection disappears.
type uploadPool struct {
	mu    sync.Mutex
	items map[string]*uploadSession
}

type uploadManifest struct {
	Dir   string
	Files []struct {
		Name, Type string
		Size       int64
	}
}

type uploadSession struct {
	mu            sync.Mutex
	manifest      uploadManifest
	file          *os.File
	offset, total int64
	expires       time.Time
	receipt       []usecase.UploadedFile
	failed        bool
}

const uploadTTL = 15 * time.Minute

func (s *uploadSession) closeFile() {
	if s.file != nil {
		name := s.file.Name()
		s.file.Close()
		os.Remove(name)
		s.file = nil
	}
}

func (p *uploadPool) expire(key string, s *uploadSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if left := time.Until(s.expires); left > 0 {
		time.AfterFunc(left, func() { p.expire(key, s) })
		return
	}
	p.mu.Lock()
	if p.items[key] == s {
		delete(p.items, key)
	}
	p.mu.Unlock()
	s.closeFile()
}

func (p *uploadPool) lookup(key string, manifest *uploadManifest, total int64) (*uploadSession, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.items[key]; s != nil {
		return s, 200
	}
	if manifest == nil {
		return nil, 410
	}
	if len(p.items) >= 2048 {
		return nil, 503
	}
	f, err := os.CreateTemp("", "mindfs-transfer-*")
	if err != nil {
		return nil, 507
	}
	if p.items == nil {
		p.items = make(map[string]*uploadSession)
	}
	s := &uploadSession{manifest: *manifest, total: total, file: f, expires: time.Now().Add(uploadTTL)}
	p.items[key] = s
	time.AfterFunc(uploadTTL, func() { p.expire(key, s) })
	return s, 200
}

func (h *HTTPHandler) handleTransfer(w http.ResponseWriter, r *http.Request, root string) {
	q := r.URL.Query()
	id, err := hex.DecodeString(q.Get("transfer"))
	if err != nil || len(id) != 16 {
		http.Error(w, "invalid transfer", 400)
		return
	}
	stage := q.Get("stage")
	var m *uploadManifest
	var total int64
	var data []byte
	var offset int64
	switch stage {
	case "start":
		if _, err := h.AppContext.GetRoot(root); err != nil {
			http.Error(w, "root not found", 404)
			return
		}
		m = &uploadManifest{}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(m) != nil || len(m.Files) == 0 || len(m.Files) > maxUploadFileCount {
			http.Error(w, "invalid file list", 400)
			return
		}
		for _, f := range m.Files {
			if f.Name == "" || f.Size < 0 {
				http.Error(w, "invalid file", 400)
				return
			}
			if f.Size > maxUploadFileRequestBytes-total {
				http.Error(w, "upload exceeds size limit", 413)
				return
			}
			total += f.Size
		}
	case "part":
		offset, err = strconv.ParseInt(q.Get("offset"), 10, 64)
		if err != nil || offset < 0 {
			http.Error(w, "invalid offset", 400)
			return
		}
		data, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil || len(data) == 0 {
			http.Error(w, "invalid part", 400)
			return
		}
	case "finish", "cancel":
	default:
		http.Error(w, "invalid stage", 400)
		return
	}
	key := root + "\x00" + q.Get("user") + "\x00" + q.Get("transfer")
	s, status := h.AppContext.uploads.lookup(key, m, total)
	if s == nil {
		http.Error(w, http.StatusText(status), status)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Now().After(s.expires) {
		http.Error(w, "transfer expired", 410)
		return
	}
	s.expires = time.Now().Add(uploadTTL)
	if stage == "cancel" {
		if s.receipt == nil {
			s.closeFile()
			s.failed = true
		}
		respondJSON(w, 200, map[string]bool{"cancelled": s.receipt == nil})
		return
	}
	if s.failed {
		http.Error(w, "transfer closed", 409)
		return
	}
	if stage == "finish" && s.receipt != nil {
		respondJSON(w, 200, map[string]any{"files": s.receipt})
		return
	}
	if s.file == nil {
		http.Error(w, "already committed", 409)
		return
	}
	switch stage {
	case "start":
		if !reflect.DeepEqual(*m, s.manifest) {
			http.Error(w, "manifest changed", 409)
			return
		}
	case "part":
		length := int64(len(data))
		if offset > s.offset || length > s.total-offset {
			http.Error(w, "unexpected offset", 409)
			return
		}
		if offset < s.offset {
			prev := make([]byte, len(data))
			if offset+length > s.offset {
				http.Error(w, "overlapping part", 409)
				return
			}
			if _, err := s.file.ReadAt(prev, offset); err != nil || !bytes.Equal(data, prev) {
				http.Error(w, "part changed", 409)
				return
			}
		} else {
			if _, err := s.file.WriteAt(data, offset); err != nil {
				http.Error(w, "staging failed", 507)
				return
			}
			s.offset += length
		}
	case "finish":
		if s.offset != s.total {
			http.Error(w, "incomplete upload", 409)
			return
		}
		var files []usecase.UploadFile
		var at int64
		for _, f := range s.manifest.Files {
			files = append(files, usecase.UploadFile{Name: f.Name, ContentType: f.Type, Reader: io.NewSectionReader(s.file, at, f.Size)})
			at += f.Size
		}
		out, err := h.service().SaveUploadedFiles(r.Context(), usecase.SaveUploadedFilesInput{RootID: root, Dir: s.manifest.Dir, Files: files})
		s.closeFile()
		if err != nil {
			s.failed = true
			respondError(w, 400, err)
			return
		}
		s.receipt = out.Files
		respondJSON(w, 200, map[string]any{"files": s.receipt})
		return
	}
	respondJSON(w, 200, map[string]int64{"offset": s.offset})
}
