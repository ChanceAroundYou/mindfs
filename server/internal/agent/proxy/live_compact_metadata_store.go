package proxy

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
)

// Only the background consumer accesses these files. Recount on first write
// after restart, then leave headroom on rotation to avoid rewriting 8 MiB
// after every request.
func (o *liveCompactMetadataObserver) write(record liveCompactMetadataRecord) {
	if err := o.appendRecord(record); err != nil {
		o.dropped.Add(1)
	}
}

func (o *liveCompactMetadataObserver) appendRecord(record liveCompactMetadataRecord) error {
	if o.dir == "" {
		return nil
	}
	dir := metadataDirForArchive(o.dir)
	path := filepath.Join(dir, liveCompactMetadataFileName)
	if !o.initialized {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		if _, err := os.Stat(path); err == nil {
			if err := o.retain(path, o.maxRows, liveCompactMetadataMaxBytes); err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		o.initialized = true
	}
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	info, statErr := f.Stat()
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if statErr != nil {
		return statErr
	}
	if closeErr != nil {
		return closeErr
	}
	o.rows++
	if o.rows > o.maxRows || info.Size() > liveCompactMetadataMaxBytes {
		return o.retain(path, o.maxRows-o.maxRows/4, liveCompactMetadataMaxBytes*3/4)
	}
	return nil
}

func (o *liveCompactMetadataObserver) retain(path string, rows, limit int) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 64*1024), 1<<20)
	var lines [][]byte
	size := 0
	trimmed := false
	for scan.Scan() {
		line := append(append([]byte{}, scan.Bytes()...), '\n')
		size += len(line)
		lines = append(lines, line)
		for len(lines) > rows || size > limit {
			size -= len(lines[0])
			lines[0] = nil
			lines = lines[1:]
			trimmed = true
		}
	}
	_ = f.Close()
	if err := scan.Err(); err != nil {
		return err
	}
	if !trimmed {
		o.rows = len(lines)
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".metadata-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	w := bufio.NewWriter(tmp)
	for _, line := range lines {
		if _, err = w.Write(line); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	err = w.Flush()
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	o.rows = len(lines)
	return nil
}
