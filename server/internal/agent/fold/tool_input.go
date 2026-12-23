package fold

import (
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

// ParseToolInputJSON extracts read-relevant fields from a raw JSON object
// span. Non-object or malformed input yields the zero value; unknown keys are
// ignored. The original bytes are never retained or logged.
func ParseToolInputJSON(body []byte, obj Span) ToolInput {
	if !obj.Valid() || obj.Start < 0 || obj.End > len(body) || body[obj.Start] != '{' {
		return ToolInput{}
	}
	return parseToolInputObject(body[obj.Start:obj.End])
}

// ParseToolInputArguments parses a tool-call arguments span that may be either
// a raw JSON object or a JSON-encoded string containing one (the shape used by
// Responses function calls and Chat Completions tool_calls).
func ParseToolInputArguments(body []byte, span Span) ToolInput {
	if !span.Valid() || span.Start < 0 || span.End > len(body) {
		return ToolInput{}
	}
	raw := body[span.Start:span.End]
	if len(raw) == 0 {
		return ToolInput{}
	}
	if raw[0] == '"' {
		decoded, err := JSONStringAt(body, span.Start, span.End)
		if err != nil {
			return ToolInput{}
		}
		return ParseToolInputText(decoded)
	}
	if raw[0] == '{' {
		return parseToolInputObject(raw)
	}
	return ToolInput{}
}

// ParseToolInputText parses decoded tool input. JSON objects use structured
// field extraction; free-form tool input is carried as Command so shell-like
// read calls can still be associated conservatively.
func ParseToolInputText(text string) ToolInput {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ToolInput{}
	}
	if trimmed[0] == '{' {
		return parseToolInputObject([]byte(trimmed))
	}
	return ToolInput{Command: trimmed}
}

func parseToolInputObject(raw []byte) ToolInput {
	out := ToolInput{}
	_ = ScanEachMember(raw, 0, func(memberKey []byte, vs, ve int) (bool, error) {
		key := strings.ToLower(strings.Trim(string(memberKey), `"`))
		switch key {
		case "file_path", "notebook_path", "path", "file":
			if out.FilePath == "" && vs < len(raw) && raw[vs] == '"' {
				out.FilePath = decodeJSONString(raw, vs, ve)
			}
		case "command", "cmd", "script":
			if out.Command == "" && vs < len(raw) && raw[vs] == '"' {
				out.Command = decodeJSONString(raw, vs, ve)
			}
		case "url", "uri":
			if out.URL == "" && vs < len(raw) && raw[vs] == '"' {
				out.URL = decodeJSONString(raw, vs, ve)
			}
		case "offset":
			out.Offset = parseJSONInt(raw, vs, ve)
		case "limit":
			out.Limit = parseJSONInt(raw, vs, ve)
		}
		return false, nil
	})
	return out
}

func decodeJSONString(raw []byte, vs, ve int) string {
	value, err := JSONStringAt(raw, vs, ve)
	if err != nil {
		return ""
	}
	return value
}

func parseJSONInt(raw []byte, vs, ve int) int64 {
	if vs < 0 || ve > len(raw) || vs >= ve {
		return 0
	}
	value, err := strconv.ParseInt(strings.TrimSpace(string(raw[vs:ve])), 10, 64)
	if err != nil {
		return 0
	}
	return value
}

// archiveReadbackMatch inspects one tool result's paired input and reports
// whether it is a read of an archive owned by this session. It is deliberately
// narrow: the tool must be a read/shell/HTTP read surface, the referenced
// archive must be in the owned set, and local absolute paths must live in the
// archive directory.
func (e *Engine) archiveReadbackMatch(req Request, owned map[string]struct{}, item Result) (string, bool) {
	signal, ok := e.archiveReadbackSignal(req, owned, item)
	return signal.Archive, ok
}

func (e *Engine) archiveReadbackSignal(req Request, owned map[string]struct{}, item Result) (FirstForwardReadSignal, bool) {
	if len(owned) == 0 {
		return FirstForwardReadSignal{}, false
	}
	input := item.ToolInput
	if input.FilePath == "" && input.Command == "" && input.URL == "" && strings.TrimSpace(item.InputSummary) != "" {
		input = ParseToolInputText(item.InputSummary)
	}
	archiveDir := ""
	if e.archive != nil {
		archiveDir = e.archive.Dir()
	}
	if input.FilePath != "" && isFileReadTool(item.ToolName) {
		if name := ownedArchiveFromPath(input.FilePath, owned, archiveDir); name != "" {
			return FirstForwardReadSignal{Archive: name, Offset: input.Offset, Limit: input.Limit}, true
		}
	}
	if input.URL != "" && isHTTPReadTool(item.ToolName) {
		if signal, ok := parseReadbackURLSignal(input.URL, owned, req.ContextID); ok {
			return signal, true
		}
	}
	if input.Command != "" && isShellTool(item.ToolName) {
		if signal, ok := shellReadsOwnedArchiveSignal(input.Command, owned, archiveDir, req.ContextID); ok {
			return signal, true
		}
	}
	return FirstForwardReadSignal{}, false
}

func isFileReadTool(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	for _, bad := range []string{"write", "edit", "create", "delete", "remove", "save", "patch", "apply", "append", "insert"} {
		if strings.Contains(lower, bad) {
			return false
		}
	}
	for _, hint := range []string{"read", "view", "open", "cat"} {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

func isShellTool(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	for _, hint := range []string{"bash", "shell", "exec", "terminal", "command", "powershell", "pwsh", "cmd", "run"} {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	if lower == "sh" || lower == "zsh" {
		return true
	}
	return false
}

func isHTTPReadTool(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	for _, bad := range []string{"write", "edit", "create", "delete", "remove", "save", "patch"} {
		if strings.Contains(lower, bad) {
			return false
		}
	}
	for _, hint := range []string{"fetch", "http", "web", "curl", "get", "request", "read", "browser"} {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

func ownedArchiveFromPath(path string, owned map[string]struct{}, archiveDir string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	// A URL is handled by parseReadbackURL, not as a file path.
	if strings.Contains(trimmed, "://") || strings.Contains(trimmed, "?") {
		return ""
	}
	clean := filepath.Clean(trimmed)
	base := filepath.Base(clean)
	if _, ok := owned[base]; !ok {
		return ""
	}
	if clean == base {
		return base
	}
	if archiveDir != "" {
		dir := filepath.Clean(archiveDir)
		if filepath.Dir(clean) == dir {
			return base
		}
		// An absolute path outside the archive directory is not trusted even
		// when its basename collides with an owned archive.
		return ""
	}
	return base
}

func parseReadbackURL(raw string, owned map[string]struct{}, contextID string) (string, bool) {
	signal, ok := parseReadbackURLSignal(raw, owned, contextID)
	return signal.Archive, ok
}

func parseReadbackURLSignal(raw string, owned map[string]struct{}, contextID string) (FirstForwardReadSignal, bool) {
	trimmed := strings.TrimSpace(strings.Trim(raw, `"'`))
	if trimmed == "" {
		return FirstForwardReadSignal{}, false
	}
	// Relative pointer URLs (/context/read?...) do not carry a scheme; url.Parse
	// parses them fine and lets us validate the path exactly.
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "context/read") {
		trimmed = "http://readback.local" + ensureLeadingSlash(trimmed)
	}
	parsedURL, err := url.Parse(trimmed)
	if err != nil || parsedURL.Path == "" {
		return FirstForwardReadSignal{}, false
	}
	path := parsedURL.Path
	if path != "/context/read" && !strings.HasSuffix(path, "/context/read") {
		return FirstForwardReadSignal{}, false
	}
	if parsedURL.RawQuery == "" {
		return FirstForwardReadSignal{}, false
	}
	values := make(map[string]string)
	for key, list := range parsedURL.Query() {
		if len(list) > 0 {
			values[key] = list[0]
		}
	}
	archiveName := values["archive"]
	if !ValidateArchiveName(archiveName) {
		return FirstForwardReadSignal{}, false
	}
	if _, ok := owned[archiveName]; !ok {
		return FirstForwardReadSignal{}, false
	}
	if contextID != "" && values["conversation_id"] != "" && values["conversation_id"] != contextID {
		return FirstForwardReadSignal{}, false
	}
	if contextID != "" && !strings.Contains(trimmed, "conversation_id=") {
		return FirstForwardReadSignal{}, false
	}
	signal := FirstForwardReadSignal{Archive: archiveName}
	for _, key := range []string{"offset", "limit"} {
		if value, present := values[key]; present && strings.TrimSpace(value) != "" {
			parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil || parsed < 0 {
				return FirstForwardReadSignal{}, false
			}
			if key == "offset" {
				signal.Offset = parsed
			} else {
				signal.Limit = parsed
			}
		}
	}
	return signal, true
}

func ensureLeadingSlash(value string) string {
	if strings.HasPrefix(value, "/") {
		return value
	}
	return "/" + value
}

func shellReadsOwnedArchive(command string, owned map[string]struct{}, archiveDir, contextID string) (string, bool) {
	signal, ok := shellReadsOwnedArchiveSignal(command, owned, archiveDir, contextID)
	return signal.Archive, ok
}

func shellReadsOwnedArchiveSignal(command string, owned map[string]struct{}, archiveDir, contextID string) (FirstForwardReadSignal, bool) {
	segments := splitShellSegments(command)
	for _, segment := range segments {
		tokens := shellTokens(segment)
		if len(tokens) == 0 {
			continue
		}
		index := 0
		for index < len(tokens) {
			token := tokens[index]
			if strings.Contains(token, "=") && !strings.HasPrefix(token, "-") {
				index++
				continue
			}
			if isShellWrapper(token) {
				index++
				continue
			}
			break
		}
		if index >= len(tokens) {
			continue
		}
		reader := strings.ToLower(filepath.Base(tokens[index]))
		reader = strings.TrimSuffix(reader, ".exe")
		args := tokens[index+1:]
		switch reader {
		case "cat", "sed", "head", "tail", "nl", "less", "more", "bat":
			for _, arg := range args {
				if strings.HasPrefix(arg, "-") {
					continue
				}
				if name := ownedArchiveFromPath(arg, owned, archiveDir); name != "" {
					return FirstForwardReadSignal{Archive: name}, true
				}
			}
		case "curl", "wget":
			for _, arg := range args {
				if arg == "-o" || arg == "-O" || strings.HasPrefix(arg, "--output") {
					return FirstForwardReadSignal{}, false
				}
			}
			for _, arg := range args {
				if strings.HasPrefix(arg, "-") {
					continue
				}
				if signal, ok := parseReadbackURLSignal(arg, owned, contextID); ok {
					return signal, true
				}
			}
		}
	}
	return FirstForwardReadSignal{}, false
}

func isShellWrapper(token string) bool {
	switch strings.ToLower(filepath.Base(token)) {
	case "sudo", "env", "time", "nice", "command", "builtin", "nohup":
		return true
	}
	return false
}

func splitShellSegments(command string) []string {
	var segments []string
	var current strings.Builder
	quote := byte(0)
	escaped := false
	for i := 0; i < len(command); i++ {
		ch := command[i]
		if escaped {
			current.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			current.WriteByte(ch)
			escaped = true
			continue
		}
		if quote != 0 {
			current.WriteByte(ch)
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			current.WriteByte(ch)
			continue
		}
		if ch == ';' || ch == '|' || ch == '&' || ch == '\n' {
			if strings.TrimSpace(current.String()) != "" {
				segments = append(segments, current.String())
			}
			current.Reset()
			continue
		}
		current.WriteByte(ch)
	}
	if strings.TrimSpace(current.String()) != "" {
		segments = append(segments, current.String())
	}
	return segments
}

func shellTokens(segment string) []string {
	var tokens []string
	var current strings.Builder
	quote := byte(0)
	escaped := false
	flush := func() {
		if current.Len() > 0 {
			tokens = append(tokens, current.String())
			current.Reset()
		}
	}
	for i := 0; i < len(segment); i++ {
		ch := segment[i]
		if escaped {
			current.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if ch == quote {
				quote = 0
				continue
			}
			current.WriteByte(ch)
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '>' || ch == '<' {
			flush()
			continue
		}
		current.WriteByte(ch)
	}
	flush()
	return tokens
}
