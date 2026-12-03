package sessionmaintenance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// 会话救援：把「进上下文但不再需要原样重放」的负载换成短占位。
//
// 只做两类无损可回滚的替换：
//  1. 内联图片块（Claude image / Codex input_image）换成文本占位；
//  2. 附件记录里超过阈值的正文长字符串换成占位（instructions / file /
//     prompt_snapshot / invoked_skills 等重复内容）。
//
// 不动对话正文、工具结果、uuid/parentUuid 链与记录数。默认先 Preview，写入前留 .bak；
// 恢复只认同目录下最近一份 .bak，不接受任意路径。

// rescueCounts 是扫描/改写单份转录时的累计量。
type rescueCounts struct {
	Images          int
	ImageBytes      int64
	Attachments     int
	AttachmentBytes int64
	ReclaimedBytes  int64
}

func (c *rescueCounts) add(other rescueCounts) {
	c.Images += other.Images
	c.ImageBytes += other.ImageBytes
	c.Attachments += other.Attachments
	c.AttachmentBytes += other.AttachmentBytes
	c.ReclaimedBytes += other.ReclaimedBytes
}

// PreviewRescue 只读：返回会移除多少图片/附件正文、预计回收多少字节。
func PreviewRescue(path string, opts Options) (RescuePreview, error) {
	preview := RescuePreview{Path: path, BackupPath: latestBackupPath(path)}
	raw, err := os.ReadFile(path)
	if err != nil {
		return preview, err
	}
	_, counts, err := planRescue(raw, opts.attachmentThreshold())
	if err != nil {
		return preview, err
	}
	preview.Images = counts.Images
	preview.ImageBytes = counts.ImageBytes
	preview.Attachments = counts.Attachments
	preview.AttachmentBytes = counts.AttachmentBytes
	preview.ReclaimedBytes = counts.ReclaimedBytes
	return preview, nil
}

// RescueTranscript 执行救援。没有可替换内容时一个字节都不写。
func RescueTranscript(path string, opts Options) (RescueResult, error) {
	result := RescueResult{Path: path}
	info, err := os.Stat(path)
	if err != nil {
		return result, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return result, err
	}
	cleaned, counts, err := planRescue(raw, opts.attachmentThreshold())
	if err != nil {
		return result, err
	}
	result.Images = counts.Images
	result.ImageBytes = counts.ImageBytes
	result.Attachments = counts.Attachments
	result.AttachmentBytes = counts.AttachmentBytes
	if counts.Images == 0 && counts.Attachments == 0 {
		return result, nil
	}
	if opts.keepBackup() {
		backup, err := writeUniqueBackup(path, raw, info.Mode().Perm())
		if err != nil {
			return result, err
		}
		result.BackupPath = backup
	}
	if err := writeFileAtomic(path, cleaned, info.Mode().Perm()); err != nil {
		return result, err
	}
	result.ReclaimedBytes = int64(len(raw) - len(cleaned))
	return result, nil
}

// RestoreLatestBackup 用同目录最近一份 .bak 覆盖当前转录；备份本身保留。
func RestoreLatestBackup(path string) (RestoreResult, error) {
	backup := latestBackupPath(path)
	if backup == "" {
		return RestoreResult{Path: path}, fmt.Errorf("no backup found for %s", filepath.Base(path))
	}
	raw, err := os.ReadFile(backup)
	if err != nil {
		return RestoreResult{Path: path, BackupPath: backup}, err
	}
	perm := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	if err := writeFileAtomic(path, raw, perm); err != nil {
		return RestoreResult{Path: path, BackupPath: backup}, err
	}
	return RestoreResult{Path: path, BackupPath: backup, RestoredBytes: int64(len(raw))}, nil
}

func planRescue(raw []byte, threshold int) ([]byte, rescueCounts, error) {
	lines := bytes.Split(raw, []byte("\n"))
	var total rescueCounts
	for i, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var value any
		if err := json.Unmarshal(line, &value); err != nil {
			// 坏行原样保留：救援工具不重写它读不懂的内容。
			continue
		}
		next, counts := rescueValue(value, threshold)
		if counts.Images == 0 && counts.Attachments == 0 {
			continue
		}
		encoded, err := marshalTranscriptLine(next)
		if err != nil {
			return nil, total, err
		}
		if grew := len(line) - len(encoded); grew > 0 {
			counts.ReclaimedBytes += int64(grew)
		}
		lines[i] = encoded
		total.add(counts)
	}
	return bytes.Join(lines, []byte("\n")), total, nil
}

func rescueValue(value any, threshold int) (any, rescueCounts) {
	switch typed := value.(type) {
	case []any:
		var counts rescueCounts
		for i, item := range typed {
			next, sub := rescueValue(item, threshold)
			typed[i] = next
			counts.add(sub)
		}
		return typed, counts
	case map[string]any:
		kind, _ := typed["type"].(string)
		if kind == "image" || kind == "input_image" {
			placeholderType := "text"
			if kind == "input_image" {
				placeholderType = "input_text"
			}
			size := imageApproxBytes(typed)
			return map[string]any{
				"type": placeholderType,
				"text": fmt.Sprintf("[image removed: ~%d bytes]", size),
			}, rescueCounts{Images: 1, ImageBytes: int64(size)}
		}
		if kind == "attachment" {
			// rendered 与 attachment 都可能带长正文；整条记录一起扫，短路径/id 不动。
			stripped, counts := stripLongStrings(typed, threshold)
			return stripped, counts
		}
		var counts rescueCounts
		for key, item := range typed {
			next, sub := rescueValue(item, threshold)
			typed[key] = next
			counts.add(sub)
		}
		return typed, counts
	default:
		return value, rescueCounts{}
	}
}

// stripLongStrings 只改附件对象里的超长字符串：短路径、状态、id 不动，
// 数组/对象结构保留，读取方看到的仍是一个合法附件记录。
func stripLongStrings(value any, threshold int) (any, rescueCounts) {
	switch typed := value.(type) {
	case string:
		if len(typed) <= threshold {
			return typed, rescueCounts{}
		}
		placeholder := fmt.Sprintf("[attachment text removed: ~%d bytes]", len(typed))
		return placeholder, rescueCounts{Attachments: 1, AttachmentBytes: int64(len(typed) - len(placeholder))}
	case []any:
		var counts rescueCounts
		for i, item := range typed {
			next, sub := stripLongStrings(item, threshold)
			typed[i] = next
			counts.add(sub)
		}
		return typed, counts
	case map[string]any:
		var counts rescueCounts
		for key, item := range typed {
			next, sub := stripLongStrings(item, threshold)
			typed[key] = next
			counts.add(sub)
		}
		return typed, counts
	default:
		return value, rescueCounts{}
	}
}

// countImageBlocks 与 rescueValue 的判定保持一致，但不改写。
func countImageBlocks(value any) (int, int64) {
	switch typed := value.(type) {
	case []any:
		var blocks int
		var size int64
		for _, item := range typed {
			n, bytes := countImageBlocks(item)
			blocks += n
			size += bytes
		}
		return blocks, size
	case map[string]any:
		kind, _ := typed["type"].(string)
		if kind == "image" || kind == "input_image" {
			return 1, int64(imageApproxBytes(typed))
		}
		var blocks int
		var size int64
		for _, item := range typed {
			n, bytes := countImageBlocks(item)
			blocks += n
			size += bytes
		}
		return blocks, size
	default:
		return 0, 0
	}
}

// marshalTranscriptLine 关掉 HTML 转义：否则代码里的 < > & 会被展开成 < 之类，
// 让「救援」本身把行变大。
func marshalTranscriptLine(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func writeFileAtomic(path string, raw []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// latestBackupPath 找同目录最大的 .bak / .bak-N；没有返回空串。
func latestBackupPath(path string) string {
	dir, base := filepath.Split(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	bestIndex := -1
	best := ""
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		index := -1
		if name == base+".bak" {
			index = 0
		} else if strings.HasPrefix(name, base+".bak-") {
			n, err := strconv.Atoi(strings.TrimPrefix(name, base+".bak-"))
			if err != nil || n <= 0 {
				continue
			}
			index = n
		}
		if index > bestIndex {
			bestIndex = index
			best = filepath.Join(dir, name)
		}
	}
	return best
}
