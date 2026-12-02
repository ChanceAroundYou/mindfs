package controlsync

// 控制通道上的下行指令。
//
// 为什么需要它：worker / edge 的本地管理面（/local/api）只接受回环请求，
// 主控明确拒绝经 relay 转发它（见 api.TestRelayHandlerRejectsLocalManagementPath），
// 所以「远程切换角色」不能靠 HTTP 代理过去。控制通道本身已经是双向认证的
// WebSocket：主控校验过 relay token，客户端也只连自己配置的主控。把指令放在
// 这条已有信任链上，既不新增入站暴露面，也不需要第二套密钥。
//
// 指令是「一次送达 + 回执」的语义：客户端执行后在同一通道写回 command-result。
// 回执超时不代表失败 —— 切换角色会重启进程，回执可能在重启前发不出去。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	// CommandSwitchRole 让目标节点切到指定角色对应的配置档。
	CommandSwitchRole = "switch-role"

	controlFrameCommand       = "command"
	controlFrameCommandResult = "command-result"
)

// ErrCommandTimeout：指令写进隧道了，但目标节点没在等待时间内回执。
// 切换角色会重启进程，这是预期内的结果之一，调用方应报「已送达」而不是失败。
var ErrCommandTimeout = errors.New("controlsync: relay command timed out")

// ErrCommandUnsupported：本端没有配置指令处理器（例如只读的诊断客户端）。
var ErrCommandUnsupported = errors.New("controlsync: command handler not configured")

// Command 是主控发给目标节点的动作。
type Command struct {
	ID    string
	Kind  string
	Role  string
	Force bool
}

// CommandResult 是目标节点的回执。
type CommandResult struct {
	ID         string
	OK         bool
	Error      string
	Message    string
	Restarting bool
	// Manual：配置已切换，但这台机器的重启方式需要人工操作（本机 system 单元）。
	Manual bool
}

// NewCommand 生成带唯一 ID 的指令；ID 用于把异步回执配回调用方。
func NewCommand(kind, role string, force bool) Command {
	return Command{ID: newCommandID(), Kind: kind, Role: role, Force: force}
}

func newCommandID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// relayCommands 是挂在一条 relayEdge 上的指令写入口与待回执表。
//
// 只属于当前这条控制通道：边控端重连会换一条新的 relayEdge，旧通道上的
// 未回执指令自然超时，不会把结果错配给新进程。
type relayCommands struct {
	mu      sync.Mutex
	writeMu sync.Mutex
	write   func([]byte) error
	pending map[string]chan CommandResult
}

func newRelayCommands() *relayCommands {
	return &relayCommands{pending: make(map[string]chan CommandResult)}
}

func (c *relayCommands) setWriter(write func([]byte) error) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.write = write
	c.mu.Unlock()
}

func (c *relayCommands) clearWriter() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.write = nil
	c.mu.Unlock()
}

func (c *relayCommands) deliver(res CommandResult) {
	if c == nil || res.ID == "" {
		return
	}
	c.mu.Lock()
	ch, ok := c.pending[res.ID]
	if ok {
		delete(c.pending, res.ID)
	}
	c.mu.Unlock()
	if ok {
		select {
		case ch <- res:
		default:
		}
	}
}

func (c *relayCommands) send(ctx context.Context, cmd Command) (CommandResult, error) {
	if c == nil {
		return CommandResult{}, ErrRelayOffline
	}
	c.mu.Lock()
	write := c.write
	if write == nil {
		c.mu.Unlock()
		return CommandResult{}, ErrRelayOffline
	}
	ch := make(chan CommandResult, 1)
	c.pending[cmd.ID] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, cmd.ID)
		c.mu.Unlock()
	}()

	data, err := json.Marshal(controlFrame{
		Type:    controlFrameCommand,
		ID:      cmd.ID,
		Command: cmd.Kind,
		Role:    cmd.Role,
		Force:   cmd.Force,
	})
	if err != nil {
		return CommandResult{}, err
	}
	c.writeMu.Lock()
	err = write(data)
	c.writeMu.Unlock()
	if err != nil {
		return CommandResult{}, fmt.Errorf("%w: %v", ErrRelayOffline, err)
	}

	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return CommandResult{}, ErrCommandTimeout
	}
}

// AttachControl 把一条刚登记的控制通道接上指令写入口。
// 返回的 edge 句柄只用于断开时清理自己那一条（重连后的新通道不能被旧清理带走）。
func (h *RelayHub) AttachControl(instanceID string, write func([]byte) error) *relayEdge {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	edge := h.edges[instanceID]
	h.mu.Unlock()
	if edge == nil {
		return nil
	}
	edge.commands.setWriter(write)
	return edge
}

// ClearControl 断开控制通道时清掉写入口；只清自己，不碰重连后的新 edge。
func (h *RelayHub) ClearControl(edge *relayEdge) {
	if edge == nil {
		return
	}
	edge.commands.clearWriter()
}

// SendCommand 向指定实例下发指令并等待回执（由 ctx 限定等待时间）。
func (h *RelayHub) SendCommand(ctx context.Context, instanceID string, cmd Command) (CommandResult, error) {
	if h == nil {
		return CommandResult{}, ErrRelayOffline
	}
	h.mu.Lock()
	edge := h.edges[instanceID]
	h.mu.Unlock()
	if edge == nil {
		return CommandResult{}, ErrRelayOffline
	}
	return edge.commands.send(ctx, cmd)
}

// DeliverCommandResult 把控制通道上收到的回执交给等待方。
func (h *RelayHub) DeliverCommandResult(instanceID string, res CommandResult) {
	if h == nil {
		return
	}
	h.mu.Lock()
	edge := h.edges[instanceID]
	h.mu.Unlock()
	if edge != nil {
		edge.commands.deliver(res)
	}
}

// ParseCommandResult 从一条上行控制帧里解析回执；不是回执返回 false。
func ParseCommandResult(data []byte) (CommandResult, bool) {
	var f controlFrame
	if err := json.Unmarshal(data, &f); err != nil || f.Type != controlFrameCommandResult {
		return CommandResult{}, false
	}
	return CommandResult{
		ID:         f.ID,
		OK:         f.OK,
		Error:      f.Error,
		Message:    f.Message,
		Restarting: f.Restarting,
		Manual:     f.Manual,
	}, true
}
