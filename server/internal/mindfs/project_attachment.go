package mindfs

import (
	"context"
	"encoding/json"
	"errors"

	"path"
	"path/filepath"
	"strings"
	"time"

	"mindfs/server/internal/fs"
)

// Only workspace user messages carry upload references. The upload service
// also issued absolute agent paths on older home-meta installations.
func workspaceUploads(root fs.RootInfo, body string) []ProjectDialogAttachment {
	var out []ProjectDialogAttachment
	for _, item := range parseWorkspaceUploads(body, uploadPrefix(root)) {
		out = append(out, item.ProjectDialogAttachment)
	}
	return out
}

type workspaceUpload struct {
	ProjectDialogAttachment
	absolute bool
}

func uploadPrefix(root fs.RootInfo) string {
	if meta := root.SharedMetaDir(); filepath.IsAbs(meta) {
		return meta + string(filepath.Separator)
	}
	return ""
}

func parseWorkspaceUploads(body, prefix string) []workspaceUpload {
	var out []workspaceUpload
	order := 0
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[file: ") || !strings.HasSuffix(line, "]") {
			continue
		}
		raw := line[len("[file: ") : len(line)-1]
		absolute := prefix != "" && strings.HasPrefix(raw, prefix)
		unknown := false
		if absolute {
			suffix := raw[len(prefix):]
			if strings.HasSuffix(prefix, "\\") {
				suffix = strings.ReplaceAll(suffix, "\\", "/")
			}
			raw = ".mindfs/" + suffix
		} else if !strings.HasPrefix(raw, ".mindfs/") {
			// A moved absolute upload can no longer be resolved without
			// source evidence. Keep its slot so later files never move up.
			slash := strings.ReplaceAll(raw, "\\", "/")
			pos := strings.LastIndex(slash, "/upload/")
			if pos < 0 || !(strings.HasPrefix(slash, "/") || (len(slash) > 2 && slash[1:3] == ":/")) {
				continue
			}
			raw = ".mindfs" + slash[pos:]
			unknown = true
		}
		rel, ok := strings.CutPrefix(raw, ".mindfs/upload/")
		if !ok || len(rel) > 300 || strings.ContainsAny(rel, "\\:\x00\r\n") {
			continue
		}
		day, name, ok := strings.Cut(rel, "/")
		if !ok || name == "" || strings.HasPrefix(name, ".") || strings.Contains(name, "/") || strings.TrimSpace(name) != name || routerReadSensitivePath(name) {
			continue
		}
		if _, err := time.Parse("2006-01-02", day); err != nil {
			continue
		}
		if _, sensitive := redactRouterReadContent(name); sensitive {
			continue
		}
		kind := "file"
		switch strings.ToLower(path.Ext(name)) {
		case ".png", ".jpg", ".jpeg", ".gif":
			kind = "image"
		}
		order++
		if !unknown {
			out = append(out, workspaceUpload{ProjectDialogAttachment: ProjectDialogAttachment{Order: order, Kind: kind, Name: name, Source: "workspace", Path: raw}, absolute: absolute})
		}
		if order >= 32 {
			break
		}
	}
	return out
}

type projectAttachmentRow struct {
	digests map[int]string
	ID      string                    `json:"message_id"`
	Seq     int64                     `json:"seq"`
	Items   []ProjectDialogAttachment `json:"attachments"`
}

// Reconstruct references from receipted user text, including messages saved
// before attachments_json was populated. Never follow caller-provided paths.
func projectAttachments(ctx context.Context, turn *ProjectContextTurn, until int64, id string, before int64) ([]projectAttachmentRow, error) {
	store := turn.holder.taskStore()
	c := projectDialogMainBinding(turn)
	rows, err := store.db.QueryContext(ctx, `
 SELECT m.id,m.seq,m.body,p.message_id IS NOT NULL,COALESCE(p.body_digest,''),COALESCE(p.proof_json,'') FROM project_dialog_messages m
 LEFT JOIN project_upload_proofs p ON p.message_id=m.id
 JOIN project_inbox_messages i ON i.request_id='dialog:'||m.id
 WHERE (p.message_id IS NULL OR (p.root_id=m.root_id AND p.project_id=m.project_id AND p.owner_id=m.owner_id
 AND p.node_id=? AND p.root_instance=? AND p.revision=?))
 AND m.root_id=? AND m.project_id=? AND m.context_key=? AND m.owner_id=?
 AND m.origin=? AND m.source='workspace' AND m.timeline='project-main'
 AND i.project_id=m.project_id AND i.root_id=m.root_id AND i.body=m.body
 AND i.session_key=? AND i.binding_version=? AND i.task_id='' AND i.state IN ('consumed','processed')
 AND m.seq<=? AND (?='' OR m.id=?) AND (?=0 OR m.seq<?)
 AND instr(m.body,'[file: ')>0 ORDER BY m.seq DESC LIMIT 11`,
		c.NodeID, c.RootInstance, c.Revision, c.RootID, c.ProjectID, c.ContextKey, c.OwnerID, ProjectDialogOriginUser, c.SessionKey, c.Revision, until, id, id, before, before)
	if err != nil {
		return nil, errors.New("ATTACHMENT_HISTORY_UNAVAILABLE")
	}
	defer rows.Close()
	out := []projectAttachmentRow{}
	for rows.Next() {
		var row projectAttachmentRow
		var body, digest, raw string
		var hasProof bool
		if err = rows.Scan(&row.ID, &row.Seq, &body, &hasProof, &digest, &raw); err != nil {
			return nil, err
		}
		prefix := uploadPrefix(store.root)
		relocated := false
		if hasProof {
			proof, e := decodeUploadProof(body, raw, digest)
			if e != nil {
				if id != "" {
					return nil, e
				}
				out = append(out, row)
				continue
			}
			relocated = prefix != proof.Prefix
			prefix = proof.Prefix
			row.digests = proof.Digests
		}
		for _, item := range parseWorkspaceUploads(body, prefix) {
			if relocated && item.absolute && row.digests[item.Order] == "" {
				continue
			}
			row.Items = append(row.Items, item.ProjectDialogAttachment)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (e *routerToolEnv) projectListAttachments(turn *ProjectContextTurn, msg ProjectDialogMessage) RouterToolSpec {
	return RouterToolSpec{Name: "router_list_attachments", Class: RouterToolRead, Object: RouterToolTask, Action: "list_attachments", Mutability: RouterToolReadOnly,
		Description: "查项目主对话已接收的用户上传引用，按消息倒序。用 message_id 和 order 读图或文本。before 传 next_before 翻页。引用不保证文件仍存在。",
		InputSchema: objectSchema(map[string]any{"before": map[string]any{"type": "integer", "minimum": 0}, "message_id": map[string]any{"type": "string"}}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var a struct {
				Before int64  `json:"before"`
				ID     string `json:"message_id"`
			}
			if err := decodeRouterReadArgs(raw, &a); err != nil || a.Before < 0 || len(a.ID) > 128 {
				return "", errors.New("INVALID_ATTACHMENT_QUERY")
			}
			if _, err := e.routerReadTargetForTurn(); err != nil {
				return "", err
			}
			rows, err := projectAttachments(ctx, turn, msg.Sequence, a.ID, a.Before)
			if err != nil {
				return "", err
			}
			out := map[string]any{"current_message_id": msg.ID}
			if len(rows) > 10 {
				rows = rows[:10]
				out["next_before"] = rows[9].Seq
			}
			out["messages"] = rows
			return marshalRouterToolJSON(out)
		}}
}

type projectMediaArgs struct {
	ID     string `json:"message_id"`
	Order  int    `json:"order"`
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Frame  int    `json:"frame"`
}

func (e *routerToolEnv) projectMediaTool(turn *ProjectContextTurn, msg ProjectDialogMessage, name string) RouterToolSpec {
	vision := name == "router_view_image"
	resource := name == "router_read_resource"
	browser := name == "router_browser_inspect"
	props := map[string]any{}
	required := []string{}
	desc := "读取上传的 UTF-8 文本、PDF 或 DOCX 正文。order 从 1 开始，省略 message_id 读取当前消息。offset 按字符翻页。"
	if !resource {
		props["message_id"] = map[string]any{"type": "string"}
		props["order"] = map[string]any{"type": "integer", "minimum": 1}
		if !vision && !browser {
			required = append(required, "order")
		}
	}
	if resource || vision || browser {
		props["path"] = map[string]any{"type": "string"}
		if resource {
			required = append(required, "path")
			desc = "按项目或授权工作树相对路径读取报告、UTF-8、PDF 或 DOCX 正文。offset 按字符翻页。看图用 router_view_image。"
		}
	}
	if browser {
		desc = "离线查看 Playwright trace.zip 的 DOM 片段、控制台警告、页面错误和截图编号。不访问网址。给相对 path，或附件 order 和可选 message_id。offset 分页。"
	}
	if vision {
		props["frame"] = map[string]any{"type": "integer", "minimum": 1, "description": "仅查看 Playwright trace.zip 截图时给 router_browser_inspect 返回的 frame。"}
		desc = "查看 PNG、JPEG 或 GIF 首帧。上传图片给 order（从 1 开始，默认当前消息，可指定 message_id）；项目或授权工作树截图只给相对 path。两种方式互斥。"
	} else {
		props["offset"] = map[string]any{"type": "integer", "minimum": 0}
	}
	action := strings.TrimPrefix(name, "router_")
	if resource {
		action = "read_project_resource"
	}
	return RouterToolSpec{Name: name, Class: RouterToolRead, Object: RouterToolTask, Action: action, Mutability: RouterToolReadOnly,
		Description: desc, InputSchema: objectSchema(props, required),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var a projectMediaArgs
			if err := decodeRouterReadArgs(raw, &a); err != nil || a.Offset < 0 || len(a.ID) > 128 || vision && a.Offset != 0 || a.Frame < 0 || !vision && a.Frame != 0 {
				return "", errors.New("INVALID_MEDIA_SELECTOR")
			}
			target, err := e.routerReadTargetForTurn()
			if err != nil {
				return "", err
			}
			base, rel := target.root, a.Path
			var expected string
			if a.Path != "" {
				if (!resource && !vision && !browser) || a.Order != 0 || a.ID != "" {
					return "", errors.New("INVALID_RESOURCE_PATH")
				}
			} else {
				if resource || a.Order < 1 || a.Order > 32 || target.auth.TaskID != "" {
					return "", errors.New("ATTACHMENT_ORDER_REQUIRED")
				}
				if a.ID == "" {
					a.ID = msg.ID
				}
				rows, err := projectAttachments(ctx, turn, msg.Sequence, a.ID, 0)
				if err != nil {
					return "", err
				}
				if len(rows) == 1 {
					for _, item := range rows[0].Items {
						if item.Order == a.Order {
							rel = strings.TrimPrefix(item.Path, ".mindfs/")
							expected = rows[0].digests[a.Order]
							break
						}
					}
				}
				if rel == "" {
					return "", errors.New("ATTACHMENT_NOT_FOUND")
				}
				base = turn.holder.taskStore().root.SharedMetaDir()
			}
			data, err := readProjectMedia(base, rel)
			if err != nil {
				return "", err
			}
			if expected != "" && uploadDigest(data) != expected {
				return "", errors.New("ATTACHMENT_CONTENT_CHANGED")
			}
			if err = ctx.Err(); err != nil {
				return "", err
			}
			var result string
			if browser || a.Frame != 0 {
				result, err = inspectProjectTrace(ctx, data, a.Offset, a.Frame)
			} else if vision {
				result, err = projectImage(data)
			} else {
				result, err = projectDocument(ctx, data, rel, a.Offset)
			}
			if err != nil {
				return "", err
			}
			if _, err = e.routerReadTargetForTurn(); err != nil {
				return "", err
			}
			if err = turn.ValidateToolCall(ctx, name); err != nil {
				return "", err
			}
			return result, nil
		}}
}
