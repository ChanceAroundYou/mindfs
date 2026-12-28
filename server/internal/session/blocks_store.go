package session

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// blocksFileTpl 与主日志 / aux 同目录，便于一起备份与一起迁移。
const blocksFileTpl = "sessions/%s.blocks.jsonl"

// blockStepSentinel 表示「本轮步序未定」——块先落盘、步后收口时用（方案 §3.3）。
const blockStepSentinel = -1

func (m *Manager) blocksPath(key string) (string, error) {
	if strings.TrimSpace(m.root.MetaDir()) == "" {
		return "", errors.New("managed dir required")
	}
	if key == "" {
		return "", errors.New("session key required")
	}
	if strings.Contains(key, "..") || strings.ContainsRune(key, filepath.Separator) || strings.Contains(key, "/") {
		return "", fmt.Errorf("invalid session key: %s", key)
	}
	return filepath.ToSlash(fmt.Sprintf(blocksFileTpl, key)), nil
}

// AppendBlocks 追加块到块流。**调用方负责 blocks 非空** —— 空切片是 no-op。
//
// 不持 m.mu 由调用方保证吗？不：这里加锁，与 appendExchange / appendExchangeAux 一致。
// 块流没有内存缓存（不像 exchanges），所以读侧不需要游标推进。
func (m *Manager) AppendBlocks(ctx context.Context, key string, blocks []Block) error {
	if len(blocks) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.appendBlocksLocked(key, blocks)
}

// appendBlocksLocked appends blocks while m.mu is held.
func (m *Manager) appendBlocksLocked(key string, blocks []Block) error {
	if len(blocks) == 0 {
		return nil
	}
	path, err := m.blocksPath(key)
	if err != nil {
		return err
	}
	file, err := m.root.OpenMetaFileAppend(path)
	if err != nil {
		return err
	}
	defer file.Close()
	writer := bufio.NewWriter(file)
	for _, block := range blocks {
		payload, err := json.Marshal(block)
		if err != nil {
			return err
		}
		if _, err := writer.Write(append(payload, '\n')); err != nil {
			return err
		}
	}
	return writer.Flush()
}

// ReadBlocks 全量读块流（按写入序，含全部 revision）。
//
// 用于复制（fork）与体检：那些场景要的是「盘上有什么」，所以不解析 revision。
// 渲染用的窗口读走 GetBlocksWindow。
func (m *Manager) ReadBlocks(ctx context.Context, key string) ([]Block, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.readBlocksAll(key)
}

// ReadResolvedBlocks 返回「用户可见」的块序列：丢掉步序未定的 provisional
// 片段（Step<0），同一 (seq,pos) 只保留最高 revision。规则与渲染窗口
// （GetBlocksWindow）同源，都是 resolveBlocks。
//
// 给需要正文的读者用（Router 转录、内容搜索）：它们要的是收口后的最终文本，
// 不是盘上的每一条记录。复制（fork）与封口本身仍走 ReadBlocks —— 那些场景
// 必须看到全部 revision。
func (m *Manager) ReadResolvedBlocks(ctx context.Context, key string) ([]Block, error) {
	raw, err := m.ReadBlocks(ctx, key)
	if err != nil {
		return nil, err
	}
	return resolveBlocks(raw, nil), nil
}

func (m *Manager) readBlocksAll(key string) ([]Block, error) {
	m.fullBlockReads++
	blocks := make([]Block, 0, 64)
	if err := m.forEachBlock(key, func(block Block) bool {
		blocks = append(blocks, block)
		return true
	}); err != nil {
		return nil, err
	}
	return blocks, nil
}

// forEachBlock 逐块流式回调块流（调用方负责 m.mu）。文件缺失等价于「没有块」。
func (m *Manager) forEachBlock(key string, fn func(Block) bool) error {
	path, err := m.blocksPath(key)
	if err != nil {
		return err
	}
	file, err := m.root.OpenMetaFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer file.Close()
	return forEachBlockLine(file, func(line []byte) bool {
		if block, ok := parseBlockLine(line); ok {
			return fn(block)
		}
		return true
	})
}

// BlocksLogAbsolutePath 返回块流的绝对路径（解析器与 AppendBlocks 一致）。
//
// 迁移提示要把「正文在哪」告诉 agent：主日志自 S2d-2 起 content 恒空，
// 只有块流行里才有可读的正文。
func (m *Manager) BlocksLogAbsolutePath(key string) string {
	path, err := m.blocksPath(key)
	if err != nil {
		return ""
	}
	abs, err := m.root.MetaFileAbsolutePath(path)
	if err != nil {
		return ""
	}
	return abs
}

// CountBlocksAfterSeq 数块流里 seq 严格大于 afterSeq 的行数。
//
// 提示文案按「行」给出读取量，而它原本数的是交换行；块流一行一块，
// 两类行数差一个数量级，必须换算，否则「读最后 2 行」只能读到两个块。
// 块流不存在（S2d-2 之前的历史会话）时返回 0，由调用方回落主日志。
func (m *Manager) CountBlocksAfterSeq(key string, afterSeq int) (int, error) {
	// 不加 m.mu：块流 append-only，读到半行写坏的尾行会被下面的解析跳过；
	// 而这里在发送路径上、文件可达数 MB，占着锁只会挡住其他会话的读写。
	path, err := m.blocksPath(key)
	if err != nil {
		return 0, err
	}
	file, err := m.root.OpenMetaFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	defer file.Close()
	// 块行可达 700KB，不能用默认 64KB token 的 bufio.Scanner；这里逐行流式读，
	// 且只取行首的 seq —— 长会话的正文与工具输出不必解码（见 blocks_stream.go）。
	count := 0
	if err := forEachBlockLine(file, func(line []byte) bool {
		if seq, ok := blockSeqFromLine(line); ok && seq > afterSeq {
			count++
		}
		return true
	}); err != nil {
		return 0, err
	}
	return count, nil
}

func exchangePathForKey(key string) (string, error) {
	return filepath.ToSlash(fmt.Sprintf(exchangeFileTpl, key)), nil
}

func blocksPathForKey(key string) (string, error) {
	return filepath.ToSlash(fmt.Sprintf(blocksFileTpl, key)), nil
}
