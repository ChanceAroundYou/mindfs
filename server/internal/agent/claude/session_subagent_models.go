package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type subagentModelRelation struct {
	selector string
	resolved string
}

type subagentModelIndex struct {
	mu     sync.Mutex
	offset int64
	byCall map[string]subagentModelRelation
}

var subagentModelIndexes sync.Map // parent transcript path -> *subagentModelIndex

// ReadSubagentSelector reads the parent tool call's configuration only.
// The child transcript may contain provider model names and is never opened.
func ReadSubagentSelector(rootPath, parentSessionID, parentToolUseID string) string {
	projects, err := claudeProjectsDir()
	if err != nil {
		return ""
	}
	return readSubagentSelector(projects, rootPath, parentSessionID, parentToolUseID)
}

func readSubagentSelector(projects, rootPath, parentSessionID, parentToolUseID string) string {
	parentSessionID = strings.TrimSpace(parentSessionID)
	parentToolUseID = strings.TrimSpace(parentToolUseID)
	if projects == "" || rootPath == "" || !safeSubagentID(parentSessionID) || parentToolUseID == "" {
		return ""
	}
	path := filepath.Join(projects, claudeProjectDirName(rootPath), parentSessionID+".jsonl")
	value, _ := subagentModelIndexes.LoadOrStore(path, &subagentModelIndex{byCall: make(map[string]subagentModelRelation)})
	index := value.(*subagentModelIndex)
	index.mu.Lock()
	defer index.mu.Unlock()
	index.update(path)
	rel := index.byCall[parentToolUseID]
	return firstNonEmpty(rel.resolved, rel.selector)
}

func safeSubagentID(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// update advances only over complete lines, so a concurrently written partial
// line is retried on the next lookup rather than permanently skipped.
func (index *subagentModelIndex) update(path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return
	}
	if info.Size() < index.offset {
		index.offset = 0
		index.byCall = make(map[string]subagentModelRelation)
	}
	if info.Size() == index.offset {
		return
	}
	if _, err := file.Seek(index.offset, io.SeekStart); err != nil {
		return
	}
	reader := bufio.NewReaderSize(file, 64*1024)
	for {
		line, consumed, err := readBoundedTranscriptLine(reader)
		if err != nil {
			return
		}
		index.offset += consumed
		if line == nil {
			continue
		}
		// Most rows are API snapshots and unrelated shell output. Decode only
		// potential Agent/Task calls and tool results carrying a child ID.
		hasChild := bytes.Contains(line, []byte(`"resolvedModel"`)) && bytes.Contains(line, []byte(`"toolUseResult"`))
		if !hasChild && !(bytes.Contains(line, []byte(`"tool_use"`)) && (bytes.Contains(line, []byte(`"Agent"`)) || bytes.Contains(line, []byte(`"Task"`)))) {
			continue
		}
		var record struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
			ToolUseResult struct {
				ResolvedModel string `json:"resolvedModel"`
			} `json:"toolUseResult"`
		}
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		var blocks []struct {
			Type, ID, Name string
			ToolUseID      string `json:"tool_use_id"`
			Input          struct {
				Model string `json:"model"`
			} `json:"input"`
		}
		if json.Unmarshal(record.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == "tool_use" && (strings.EqualFold(b.Name, "Agent") || strings.EqualFold(b.Name, "Task")) && b.ID != "" {
				relation := index.byCall[b.ID]
				relation.selector = strings.TrimSpace(b.Input.Model)
				index.byCall[b.ID] = relation
			}
			if b.Type == "tool_result" && b.ToolUseID != "" && record.ToolUseResult.ResolvedModel != "" {
				relation := index.byCall[b.ToolUseID]
				relation.resolved = strings.TrimSpace(record.ToolUseResult.ResolvedModel)
				index.byCall[b.ToolUseID] = relation
			}
		}
	}
}

// Limit retained bytes per JSONL row; oversized log/blob rows are discarded
// while still advancing the incremental cursor after the final newline.
func readBoundedTranscriptLine(reader *bufio.Reader) ([]byte, int64, error) {
	const maxLine = 8 * 1024 * 1024
	var line []byte
	var count int64
	oversized := false
	for {
		fragment, err := reader.ReadSlice('\n')
		if count == 0 && err == nil {
			return fragment, int64(len(fragment)), nil
		}
		count += int64(len(fragment))
		if !oversized {
			if len(line)+len(fragment) > maxLine {
				line = nil
				oversized = true
			} else {
				line = append(line, fragment...)
			}
		}
		if err == nil {
			return line, count, nil
		}
		if err != bufio.ErrBufferFull {
			return nil, 0, err
		}
	}
}

func (s *session) SubagentSelector(parentToolUseID, taskID string) string {
	s.mu.RLock()
	selector := s.subagentSelectors[strings.TrimSpace(parentToolUseID)]
	s.mu.RUnlock()
	if selector != "" {
		return selector
	}
	return readSubagentSelector(s.claudeProjectsDir(), s.rootPath, s.SessionID(), parentToolUseID)
}

func (s *session) rememberSubagentSelector(callID, selector string) {
	callID, selector = strings.TrimSpace(callID), strings.TrimSpace(selector)
	if callID == "" || selector == "" {
		return
	}
	s.mu.Lock()
	if s.subagentSelectors == nil {
		s.subagentSelectors = make(map[string]string)
	}
	s.subagentSelectors[callID] = selector
	s.mu.Unlock()
}
