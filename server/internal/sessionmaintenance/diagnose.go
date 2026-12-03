package sessionmaintenance

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Diagnose 只读取转录与锁目录，不修改任何文件。
func Diagnose(entries []Entry, opts Options) Report {
	report := Report{Scanned: len(entries)}
	for _, entry := range entries {
		adapter := ForHarness(entry.Agent)
		if adapter == nil {
			report.Sessions = append(report.Sessions, SessionReport{
				SessionKey:  entry.SessionKey,
				Agent:       entry.Agent,
				RuntimePath: entry.RuntimePath,
				RootID:      entry.RootID,
				ProjectName: entry.ProjectName,
				SessionName: entry.SessionName,
				Unsupported: "当前 harness 不支持会话维护",
			})
			continue
		}
		paths, err := adapter.TranscriptPaths(entry, opts)
		if err != nil {
			report.Sessions = append(report.Sessions, SessionReport{
				SessionKey:  entry.SessionKey,
				Agent:       entry.Agent,
				RuntimePath: entry.RuntimePath,
				RootID:      entry.RootID,
				ProjectName: entry.ProjectName,
				SessionName: entry.SessionName,
				Error:       err.Error(),
			})
			continue
		}
		for _, path := range paths {
			item := SessionReport{
				SessionKey:     entry.SessionKey,
				Agent:          entry.Agent,
				AgentSessionID: entry.AgentSessionID,
				Path:           path,
				RuntimePath:    entry.RuntimePath,
				RootID:         entry.RootID,
				ProjectName:    entry.ProjectName,
				SessionName:    entry.SessionName,
			}
			if item.RuntimePath != "" {
				if _, err := os.Stat(item.RuntimePath); err != nil && os.IsNotExist(err) {
					item.RuntimeMissing = true
				}
			}
			stats := inspectTranscript(path)
			item.Bytes, item.Lines = stats.bytes, stats.lines
			item.ModifiedAt = stats.modifiedAt
			item.ImageBytes, item.ImageBlocks = stats.imageBytes, stats.imageBlocks
			item.AttachmentBytes, item.AttachmentItems = stats.attachmentBytes, stats.attachmentItems
			if !adapter.SupportsImages() && stats.imageBlocks > 0 {
				item.Unsupported = "当前 harness 暂不支持安全改写图片块"
			}
			report.Sessions = append(report.Sessions, item)
		}
	}
	locksDir := ""
	for _, entry := range entries {
		if adapter := ForHarness(entry.Agent); adapter != nil {
			locksDir = adapter.LocksDir(opts)
			if locksDir != "" {
				break
			}
		}
	}
	if locksDir != "" {
		report.StaleLocks = findStaleLocks(locksDir)
	}
	return report
}

// 诊断会逐行扫完整份转录；这里用字节比较代替 string 转换，并先按最常见的关键字
// 预筛。per-line 的 string/contains 分配曾让大转录诊断超过前端 10s deadline。
var imageMarkerHint = []byte("image")
var attachmentMarkerHint = []byte(`"attachment":{`)

var imageBlockMarkers = [][]byte{
	[]byte(`"type":"image"`),
	[]byte(`"type": "image"`),
	[]byte(`"type":"input_image"`),
	[]byte(`"type": "input_image"`),
}

type transcriptStats struct {
	bytes           int64
	lines           int
	modifiedAt      int64
	imageBytes      int64
	imageBlocks     int
	attachmentBytes int64
	attachmentItems int
}

// inspectTranscript 逐行扫完整份转录。为了不把 400MB 会话拖到超时，只对命中
// 图片/附件标记的行做 JSON 解析；其余行只数字节与行数。
func inspectTranscript(path string) transcriptStats {
	stats := transcriptStats{}
	info, err := os.Stat(path)
	if err != nil {
		return stats
	}
	stats.bytes = info.Size()
	stats.modifiedAt = info.ModTime().UnixMilli()
	f, err := os.Open(path)
	if err != nil {
		return stats
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	threshold := defaultAttachmentThreshold
	for scanner.Scan() {
		stats.lines++
		line := scanner.Bytes()
		if bytesContainImageBlock(line) {
			var value any
			if err := json.Unmarshal(line, &value); err == nil {
				blocks, size := countImageBlocks(value)
				stats.imageBlocks += blocks
				stats.imageBytes += size
			}
			continue
		}
		// 小于阈值的附件行不可能含可救援的长字符串，先按长度筛掉。
		if len(line) > threshold && bytes.Contains(line, attachmentMarkerHint) {
			var value any
			if err := json.Unmarshal(line, &value); err == nil {
				_, counts := rescueValue(value, threshold)
				stats.attachmentItems += counts.Attachments
				stats.attachmentBytes += counts.AttachmentBytes
			}
		}
	}
	return stats
}

func bytesContainImageBlock(line []byte) bool {
	if !bytes.Contains(line, imageMarkerHint) {
		return false
	}
	for _, marker := range imageBlockMarkers {
		if bytes.Contains(line, marker) {
			return true
		}
	}
	return false
}

func findStaleLocks(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSuffix(entry.Name(), ".json"))
		if err != nil || pid <= 0 || pidAlive(pid) {
			continue
		}
		out = append(out, filepath.Join(dir, entry.Name()))
	}
	return out
}

// CleanLocks 只删除 PID 已死的锁。任何 stat/删除错误都留在 Failed，不静默成功。
func CleanLocks(dir string) LockResult {
	var result LockResult
	for _, path := range findStaleLocks(dir) {
		if err := os.Remove(path); err != nil {
			result.Failed = append(result.Failed, path)
			continue
		}
		result.Removed = append(result.Removed, path)
	}
	return result
}
