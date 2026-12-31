package mindfs

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"strings"
)

// Only parse the recorded trace stream. Do not extract files, follow URLs,
// execute page scripts, or include network payloads, arguments or form values.
func inspectProjectTrace(ctx context.Context, data []byte, offset, want int) (string, error) {
	invalid := errors.New("PLAYWRIGHT_TRACE_INVALID_OR_TOO_LARGE")
	zipReader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(zipReader.File) > 10000 {
		return "", invalid
	}
	items := []map[string]any{}
	var total, frames, records int
	var expanded uint64
	for _, f := range zipReader.File {
		if path.Base(f.Name) != f.Name || !strings.HasSuffix(f.Name, ".trace") {
			continue
		}
		if f.UncompressedSize64 > 24<<20-expanded {
			return "", invalid
		}
		expanded += f.UncompressedSize64
		rd, err := f.Open()
		if err != nil {
			return "", invalid
		}
		scan := bufio.NewScanner(rd)
		scan.Buffer(make([]byte, 4096), 4<<20)
		for scan.Scan() {
			if ctx.Err() != nil {
				rd.Close()
				return "", ctx.Err()
			}
			records++
			var e traceEvent
			if records > 50000 || json.Unmarshal(scan.Bytes(), &e) != nil {
				rd.Close()
				return "", invalid
			}
			row := map[string]any{"type": e.Type}
			switch e.Type {
			case "screencast-frame":
				frames++
				if want == frames {
					rd.Close()
					return projectTraceFrame(zipReader, e.SHA1)
				}
				row["frame"], row["width"], row["height"] = frames, e.Width, e.Height
			case "console":
				if e.MessageType != "error" && e.MessageType != "warning" {
					continue
				}
				row["level"], row["text"] = e.MessageType, traceText(e.Text)
			case "event":
				if e.Method != "pageError" {
					continue
				}
				row["type"], row["text"] = "pageError", traceText(e.Params.Error.Error.Message)
			case "frame-snapshot":
				if !e.Snapshot.IsMainFrame {
					continue
				}
				row["name"] = traceText(e.Snapshot.SnapshotName)
				var dom strings.Builder
				renderTraceDOM(&dom, e.Snapshot.HTML, 0)
				row["dom_fragment"] = traceText(dom.String())
			default:
				continue
			}
			if total >= offset && len(items) < 16 {
				items = append(items, row)
			}
			total++
		}
		rd.Close()
		if scan.Err() != nil {
			return "", invalid
		}
	}
	if want != 0 {
		return "", errors.New("TRACE_FRAME_NOT_FOUND")
	}
	if records == 0 {
		return "", invalid
	}
	out := map[string]any{"source": "playwright_trace", "live": false, "items": items, "frames": frames, "total": total, "dom": "fragments only; […] marks a reference to an earlier snapshot"}
	if offset < total-len(items) {
		out["next_offset"] = offset + len(items)
	}
	return marshalRouterToolJSON(out)
}

type traceEvent struct {
	Type, Text, MessageType, Method, SHA1 string
	Width, Height                         int
	Params                                struct {
		Error struct{ Error struct{ Message string } }
	}
	Snapshot struct {
		IsMainFrame  bool
		SnapshotName string
		HTML         any
	}
}

func traceText(s string) string {
	clean, _ := redactRouterReadContent(s)
	text, _ := truncateRouterReadContent(clean, 900)
	return text
}

func renderTraceDOM(out *strings.Builder, node any, depth int) {
	if depth > 48 || out.Len() > 1200 {
		return
	}
	switch v := node.(type) {
	case string:
		out.WriteString(v)
	case []any:
		if len(v) == 0 {
			return
		}
		tag, ok := v[0].(string)
		if !ok {
			out.WriteString("[…]")
			return
		}
		switch strings.ToLower(tag) {
		case "script", "style", "input", "textarea", "select", "noscript", "head":
			return
		}
		out.WriteString("<" + tag + ">")
		for _, child := range v[1:] {
			renderTraceDOM(out, child, depth+1)
		}
	}
}

func projectTraceFrame(z *zip.Reader, name string) (string, error) {
	if name == "" || path.Base(name) != name || strings.Contains(name, "\\") {
		return "", errors.New("INVALID_FRAME_NAME")
	}
	for _, f := range z.File {
		if f.Name != "resources/"+name || f.UncompressedSize64 > projectMediaLimit {
			continue
		}
		rd, err := f.Open()
		if err != nil {
			break
		}
		defer rd.Close()
		b, err := io.ReadAll(io.LimitReader(rd, projectMediaLimit+1))
		if err != nil || len(b) > projectMediaLimit {
			break
		}
		return projectImage(b)
	}
	return "", errors.New("TRACE_FRAME_UNAVAILABLE")
}
