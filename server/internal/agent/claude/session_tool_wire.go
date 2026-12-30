package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"iter"
	"strings"

	sdk "github.com/roasbeef/claude-agent-sdk-go"
)

// The pinned SDK only retains type/text on UserContentBlock. Read the original
// result blocks before they lose tool_use_id and is_error. Keep SDK process,
// control messages, writes, cancellation and shutdown on the same transport.
type toolWireRunner struct {
	sdk.SubprocessRunner
	stdout io.Reader
}

func (r *toolWireRunner) Start(ctx context.Context, args, env []string, cwd string) (io.WriteCloser, io.ReadCloser, io.ReadCloser, error) {
	stdin, stdout, stderr, err := r.SubprocessRunner.Start(ctx, args, env, cwd)
	r.stdout = stdout
	return stdin, stdout, stderr, err
}

func (r *toolWireRunner) ProcessID() int {
	if proc, ok := r.SubprocessRunner.(interface{ ProcessID() int }); ok {
		return proc.ProcessID()
	}
	return 0
}

type toolWireTransport struct {
	*sdk.SubprocessTransport
	runner *toolWireRunner
}

func newToolWireTransport(runner sdk.SubprocessRunner, opts *sdk.Options) *toolWireTransport {
	r := &toolWireRunner{SubprocessRunner: runner}
	return &toolWireTransport{sdk.NewSubprocessTransportWithRunner(r, opts), r}
}

func withClaudeToolWire(opts []sdk.Option) ([]sdk.Option, error) {
	config := sdk.DefaultOptions()
	for _, apply := range opts {
		apply(&config)
	}
	path, err := sdk.DiscoverCLIPath(&config)
	if err != nil {
		return nil, err
	}
	return append(opts, sdk.WithTransport(newToolWireTransport(sdk.NewLocalSubprocessRunner(path), &config))), nil
}

// This is the SDK pump's sole stdout reader. Match the pinned transport's
// JSONL limit, error propagation and backpressure. Never read ahead in a
// separate goroutine or assign results by arrival order.
func (t *toolWireTransport) ReadMessages(ctx context.Context) iter.Seq2[sdk.Message, error] {
	return func(yield func(sdk.Message, error) bool) {
		scanner := bufio.NewScanner(t.runner.stdout)
		scanner.Buffer(make([]byte, 64<<10), 10<<20)
		for ctx.Err() == nil && scanner.Scan() {
			line := scanner.Bytes()
			if len(line) == 0 {
				continue
			}
			msg, err := sdk.ParseMessage(line)
			if m, ok := msg.(sdk.UserMessage); ok && err == nil {
				msg = withWireResults(m, line)
			}
			if !yield(msg, err) {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			yield(nil, err)
		}
	}
}

type wireToolResult struct {
	Type    string `json:"type"`
	ID      string `json:"tool_use_id"`
	Failed  bool   `json:"is_error"`
	Content any    `json:"content"`
}

type toolResultBatch struct {
	sdk.UserMessage
	results []wireToolResult
}

func withWireResults(msg sdk.UserMessage, line []byte) sdk.Message {
	var frame struct {
		Message struct {
			Content []wireToolResult `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &frame) != nil {
		return msg
	}
	var results []wireToolResult
	for _, block := range frame.Message.Content {
		if block.Type == "tool_result" {
			block.ID = strings.TrimSpace(block.ID)
			results = append(results, block)
		}
	}
	if len(results) == 0 {
		return msg
	}
	// parent_tool_use_id routes a subagent. It is not the child result ID.
	if len(results) == 1 && results[0].ID == "" {
		if payload, ok := msg.ToolUseResult.(map[string]any); ok {
			results[0].ID = firstNonEmpty(stringMeta(payload, "tool_use_id"), stringMeta(payload, "toolUseId"))
		}
	}
	return toolResultBatch{msg, results}
}

func (s *session) handleToolResultBatch(batch toolResultBatch) {
	for _, block := range batch.results {
		if block.ID == "" {
			continue
		}
		base, ok := s.popPendingToolCall(block.ID)
		if !ok {
			continue
		}
		m := batch.UserMessage
		// A top-level result describes one tool. A batch must keep per-block
		// output isolated, including failures and empty results.
		if len(batch.results) > 1 || m.ToolUseResult == nil {
			m.ToolUseResult = block.Content
		}
		m.Message.Content = nil
		update, ok := projectToolResult(base, m, block)
		if !ok {
			continue
		}
		s.publishToolResult(m, update)
	}
}
