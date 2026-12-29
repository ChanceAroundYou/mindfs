package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
)

// GetBlocksWindow 返回窗口内 seq 的块，已解析 revision 并按 (seq,pos) 升序。
func (m *Manager) GetBlocksWindow(ctx context.Context, key string, seqSet map[int]bool) ([]Block, error) {
	window, err := m.GetBlocksWindowSnapshot(ctx, key, seqSet)
	return window.Blocks, err
}

// BlocksWindowSnapshot 保存本次读取的文件身份和长度，供旧会话惰性回填时检查并发写入。
type BlocksWindowSnapshot struct {
	Blocks []Block
	key    string
	info   os.FileInfo
}

// GetBlocksWindowSnapshot 只在打开文件并确定读取上界时持有项目锁。块流只追加，
// 重写走原子替换，所以旧文件描述符上的固定长度前缀在解锁后仍是同一份快照。
func (m *Manager) GetBlocksWindowSnapshot(ctx context.Context, key string, seqSet map[int]bool) (BlocksWindowSnapshot, error) {
	var window BlocksWindowSnapshot
	if err := ctx.Err(); err != nil {
		return window, err
	}
	minSeq := 0
	for seq, include := range seqSet {
		if include && seq > 0 && (minSeq == 0 || seq < minSeq) {
			minSeq = seq
		}
	}
	if minSeq == 0 {
		window.Blocks = []Block{}
		return window, nil
	}
	path, err := m.blocksPath(key)
	if err != nil {
		return window, err
	}
	m.mu.Lock()
	file, info, err := m.openBlocksWindowLocked(ctx, path)
	m.mu.Unlock()
	if err != nil {
		return window, err
	}
	window.key, window.info = key, info
	if file == nil {
		window.Blocks = []Block{}
		return window, nil
	}
	defer file.Close()
	raw, err := readBlockTail(ctx, file, info.Size(), minSeq, seqSet)
	if err != nil && ctx.Err() == nil {
		// 反向读失败仍尝试正向流式读取同一份快照，不把取消当成 I/O 异常。
		raw = nil
		err = forEachBlockLine(io.NewSectionReader(file, 0, info.Size()), func(line []byte) bool {
			if ctx.Err() != nil {
				return false
			}
			if b, ok := parseBlockLine(line); ok && seqSet[b.Seq] {
				raw = append(raw, b)
			}
			return true
		})
	}
	if ctx.Err() != nil {
		return window, ctx.Err()
	}
	if err != nil {
		return window, err
	}
	window.Blocks = resolveBlocks(raw, seqSet)
	return window, ctx.Err()
}

func (m *Manager) openBlocksWindowLocked(ctx context.Context, path string) (*os.File, os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	file, err := m.root.OpenMetaFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// AppendBackfillIfUnchanged 只在读取后无人追加、替换或删除块流时提交回填。
// 返回 false 表示当前快照已过期，调用方应重新读取，不能把旧内容盖到新正文上。
func (m *Manager) AppendBackfillIfUnchanged(ctx context.Context, window BlocksWindowSnapshot, blocks []Block) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	path, err := m.blocksPath(window.key)
	if err != nil {
		return false, err
	}
	info, err := m.root.StatMetaFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if info == nil {
		if window.info != nil {
			return false, nil
		}
		// 读到无块流的老会话后，可能整个会话已被删除，不得重建孤立的正文文件。
		if _, err := m.getSessionMetaUnsafe(window.key); err != nil {
			return false, err
		}
	} else if window.info == nil || !os.SameFile(info, window.info) || info.Size() != window.info.Size() {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := m.appendBlocksLocked(window.key, blocks); err != nil {
		return false, err
	}
	return true, nil
}

// readBlocksWindowTail 给已经持有 m.mu 的追加消息、投递日志路径读取原始块。
func (m *Manager) readBlocksWindowTail(path string, minSeq int) ([]Block, bool) {
	if minSeq <= 0 {
		return nil, false
	}
	ctx := context.Background()
	file, info, err := m.openBlocksWindowLocked(ctx, path)
	if err != nil {
		return nil, false
	}
	if file == nil {
		return []Block{}, true
	}
	defer file.Close()
	blocks, err := readBlockTail(ctx, file, info.Size(), minSeq, nil)
	return blocks, err == nil
}

// readBlockTail 从尾部按块反向读，每个字节只读一次。跨块行暂存片段，
// 找到行首才拼接（单行可超过多个 chunk）。最后恢复文件序，确保同 revision
// 的后写记录仍优先。只用可解析的普通低 seq 行作为边界，追加消息可以乱序。
func readBlockTail(ctx context.Context, file io.ReaderAt, size int64, minSeq int, seqSet map[int]bool) ([]Block, error) {
	const chunk = int64(512 << 10)
	var blocks []Block
	var fragments [][]byte
	finishLine := false
scan:
	for end := size; end > 0; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		start := max(0, end-chunk)
		if finishLine {
			// 定位到窗口边界后仅补齐块首的半行，不再预读整个 chunk。
			start = max(0, end-(64<<10))
		}
		buf := make([]byte, end-start)
		if _, err := file.ReadAt(buf, start); err != nil {
			return nil, err
		}
		stop := false
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			i := bytes.LastIndexByte(buf, '\n')
			if i < 0 && start > 0 {
				fragments = append(fragments, buf)
				break
			}
			line := buf[i+1:]
			if len(fragments) > 0 {
				fragments = append(fragments, line)
				slices.Reverse(fragments)
				line = bytes.Join(fragments, nil)
				fragments = nil
			}
			line = bytes.TrimSpace(line)
			if seq, ok := blockSeqFromLine(line); ok && seq > 0 {
				if seq < minSeq {
					var probe struct {
						Seq          int    `json:"seq"`
						SteerQueueID string `json:"steer_queue_id"`
					}
					if !stop && json.Unmarshal(line, &probe) == nil && probe.Seq > 0 && probe.Seq < minSeq && probe.SteerQueueID == "" {
						stop = true
					}
				} else if seqSet == nil || seqSet[seq] {
					if block, ok := parseBlockLine(line); ok {
						blocks = append(blocks, block)
					}
				}
			}
			if finishLine {
				break scan
			}
			if i < 0 {
				break
			}
			buf = buf[:i]
		}
		if stop {
			finishLine = true
		}
		end = start
	}
	slices.Reverse(blocks)
	return blocks, nil
}
