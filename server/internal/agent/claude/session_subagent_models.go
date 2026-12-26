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
	taskID   string
}

type subagentModelIndex struct {
	mu     sync.Mutex
	offset int64
	byCall map[string]subagentModelRelation
}

var subagentModelIndexes sync.Map   // parent transcript path -> *subagentModelIndex
var subagentReportedModels sync.Map // child transcript path -> *subagentReportedIndex

type subagentReportedIndex struct {
	mu     sync.Mutex
	offset int64
	model  string
}

// ReadSubagentModels reads only the precisely linked child, returning the CLI
// selector and the model recorded by that child's assistant messages.
func ReadSubagentModels(rootPath, parentSessionID, parentToolUseID string) (selector, reported string) {
	projects, err := claudeProjectsDir()
	if err != nil {
		return "", ""
	}
	return readSubagentModels(projects, rootPath, parentSessionID, parentToolUseID, "", true)
}

func readSubagentModels(projects, rootPath, parentSessionID, parentToolUseID, taskID string, wantModel bool) (selector, reported string) {
	parentSessionID = strings.TrimSpace(parentSessionID)
	parentToolUseID = strings.TrimSpace(parentToolUseID)
	if projects == "" || rootPath == "" || !safeSubagentID(parentSessionID) || (parentToolUseID == "" && taskID == "") {
		return "", ""
	}
	base := filepath.Join(projects, claudeProjectDirName(rootPath))
	parentPath := filepath.Join(base, parentSessionID+".jsonl")
	if parentToolUseID != "" {
		indexValue, _ := subagentModelIndexes.LoadOrStore(parentPath, &subagentModelIndex{byCall: make(map[string]subagentModelRelation)})
		index := indexValue.(*subagentModelIndex)
		index.mu.Lock()
		index.update(parentPath)
		relation := index.byCall[parentToolUseID]
		index.mu.Unlock()
		selector = firstNonEmpty(relation.resolved, relation.selector)
		if taskID == "" {
			taskID = relation.taskID
		} else if relation.taskID != "" && taskID != relation.taskID {
			return selector, ""
		}
	}
	if !wantModel || !safeSubagentID(taskID) {
		return selector, ""
	}
	childPath := filepath.Join(base, parentSessionID, "subagents", "agent-"+taskID+".jsonl")
	indexValue, _ := subagentReportedModels.LoadOrStore(childPath, &subagentReportedIndex{})
	index := indexValue.(*subagentReportedIndex)
	index.mu.Lock()
	index.update(childPath, taskID)
	reported = index.model
	index.mu.Unlock()
	return selector, reported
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
		hasChild := bytes.Contains(line, []byte(`"agentId"`)) && bytes.Contains(line, []byte(`"toolUseResult"`))
		if !hasChild && !(bytes.Contains(line, []byte(`"tool_use"`)) && (bytes.Contains(line, []byte(`"Agent"`)) || bytes.Contains(line, []byte(`"Task"`)))) {
			continue
		}
		var record struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
			ToolUseResult struct {
				AgentID       string `json:"agentId"`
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
			if b.Type == "tool_result" && b.ToolUseID != "" && record.ToolUseResult.AgentID != "" {
				relation := index.byCall[b.ToolUseID]
				relation.taskID = strings.TrimSpace(record.ToolUseResult.AgentID)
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

func (index *subagentReportedIndex) update(path, taskID string) {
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
		index.model = ""
	}
	if info.Size() == index.offset {
		return
	}
	if _, err = file.Seek(index.offset, io.SeekStart); err != nil {
		return
	}
	reader := bufio.NewReaderSize(file, 64*1024)
	for {
		line, consumed, err := readBoundedTranscriptLine(reader)
		if err != nil {
			return
		}
		index.offset += consumed
		if line == nil || !bytes.Contains(line, []byte(`"assistant"`)) || !bytes.Contains(line, []byte(`"model"`)) {
			continue
		}
		var record struct {
			Type    string `json:"type"`
			AgentID string `json:"agentId"`
			Message struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &record) == nil && record.Type == "assistant" && (record.AgentID == "" || record.AgentID == taskID) {
			if model := strings.TrimSpace(record.Message.Model); model != "" {
				index.model = model
			}
		}
	}
}

func (s *session) SubagentModel(parentToolUseID, taskID string) string {
	parentToolUseID = strings.TrimSpace(parentToolUseID)
	s.mu.RLock()
	model := s.subagentModels[parentToolUseID]
	s.mu.RUnlock()
	if model != "" {
		return model
	}
	// A task ID already identifies the exact child transcript. Avoid scanning
	// a large parent transcript during every first live child message.
	if safeSubagentID(taskID) {
		if owner := strings.TrimSpace(s.taskInfo(taskID).ToolUseID); owner != "" && parentToolUseID != "" && owner != parentToolUseID {
			return ""
		}
		_, model = readSubagentModels(s.claudeProjectsDir(), s.rootPath, s.SessionID(), "", taskID, true)
		return model
	}
	_, model = readSubagentModels(s.claudeProjectsDir(), s.rootPath, s.SessionID(), parentToolUseID, "", true)
	return model
}

func (s *session) SubagentSelector(parentToolUseID, taskID string) string {
	s.mu.RLock()
	selector := s.subagentSelectors[strings.TrimSpace(parentToolUseID)]
	s.mu.RUnlock()
	if selector != "" {
		return selector
	}
	readSelector, _ := readSubagentModels(s.claudeProjectsDir(), s.rootPath, s.SessionID(), parentToolUseID, taskID, false)
	return firstNonEmpty(readSelector, selector)
}

func (s *session) rememberSubagentModel(parentToolUseID, model string) {
	parentToolUseID, model = strings.TrimSpace(parentToolUseID), strings.TrimSpace(model)
	if parentToolUseID == "" || model == "" {
		return
	}
	s.mu.Lock()
	if s.subagentModels == nil {
		s.subagentModels = make(map[string]string)
	}
	s.subagentModels[parentToolUseID] = model
	s.mu.Unlock()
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
