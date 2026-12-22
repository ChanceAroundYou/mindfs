package controlsync

import (
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// wsConn 把一条 WS 连接伪装成 net.Conn，供 net/http 在其上跑普通 HTTP 服务。
//
// 读侧必须自己持有 deadline：gorilla 在任何一次读错误后会把该错误永久缓存
// （Conn.readErr），此后 SetReadDeadline 只改 TCP 超时、不会清掉它。net/http
// 接管连接（Hijack）时会先给 conn 设一个「过去」的读 deadline 来打断后台读，
// 若把它转发给 gorilla，这条 relay 通道上的所有后续读都会永久返回
// `read i/o timeout`，被中继的 /ws 立刻断开——浏览器端就表现为黄⇄红来回跳。
// 因此读在这里由独立的 pump goroutine 完成，deadline 只在本层生效。
type wsConn struct {
	conn *websocket.Conn
	wmu  sync.Mutex

	rmu     sync.Mutex
	pending []byte
	readErr error

	dm       sync.Mutex
	deadline time.Time
	wake     chan struct{}

	chunks chan wsChunk
	done   chan struct{}
	once   sync.Once
}

type wsChunk struct {
	data []byte
	err  error
}

func NewWSConn(conn *websocket.Conn) *wsConn {
	c := &wsConn{
		conn:   conn,
		wake:   make(chan struct{}),
		chunks: make(chan wsChunk, 1),
		done:   make(chan struct{}),
	}
	go c.pump()
	return c
}

// pump 是唯一碰 gorilla 读路径的 goroutine。它不设任何 deadline：超时由
// Read 侧按本层 deadline 判定，避免超时错误落进 gorilla 的 readErr 缓存。
func (c *wsConn) pump() {
	buf := make([]byte, 32*1024)
	for {
		_, r, err := c.conn.NextReader()
		if err != nil {
			c.deliver(wsChunk{err: normalizeWSError(err)})
			return
		}
		for {
			n, err := r.Read(buf)
			if n > 0 {
				data := make([]byte, n)
				copy(data, buf[:n])
				if !c.deliver(wsChunk{data: data}) {
					return
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				c.deliver(wsChunk{err: normalizeWSError(err)})
				return
			}
		}
	}
}

func (c *wsConn) deliver(chunk wsChunk) bool {
	select {
	case c.chunks <- chunk:
		return true
	case <-c.done:
		return false
	}
}

func normalizeWSError(err error) error {
	if err == nil {
		return nil
	}
	if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		return io.EOF
	}
	return err
}

func (c *wsConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.rmu.Lock()
	defer c.rmu.Unlock()
	for {
		if len(c.pending) > 0 {
			n := copy(p, c.pending)
			c.pending = c.pending[n:]
			return n, nil
		}
		if c.readErr != nil {
			return 0, c.readErr
		}
		deadline, wake := c.readDeadline()
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return 0, os.ErrDeadlineExceeded
		}
		var timerC <-chan time.Time
		var timer *time.Timer
		if !deadline.IsZero() {
			timer = time.NewTimer(time.Until(deadline))
			timerC = timer.C
		}
		select {
		case chunk := <-c.chunks:
			stopTimer(timer)
			if chunk.err != nil {
				c.readErr = chunk.err
				return 0, chunk.err
			}
			c.pending = chunk.data
		case <-wake:
			stopTimer(timer)
		case <-c.done:
			stopTimer(timer)
			return 0, net.ErrClosed
		case <-timerC:
			return 0, os.ErrDeadlineExceeded
		}
	}
}

func stopTimer(t *time.Timer) {
	if t == nil {
		return
	}
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}

func (c *wsConn) readDeadline() (time.Time, chan struct{}) {
	c.dm.Lock()
	defer c.dm.Unlock()
	return c.deadline, c.wake
}

func (c *wsConn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	w, err := c.conn.NextWriter(websocket.BinaryMessage)
	if err != nil {
		return 0, err
	}
	n, err := w.Write(p)
	if err != nil {
		_ = w.Close()
		return n, err
	}
	if err := w.Close(); err != nil {
		return n, err
	}
	return n, nil
}

func (c *wsConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.conn.Close()
}

func (c *wsConn) LocalAddr() net.Addr  { return c.conn.LocalAddr() }
func (c *wsConn) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }

func (c *wsConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	return c.SetWriteDeadline(t)
}

// SetReadDeadline 只改本层的读 deadline，绝不转发给 gorilla。
func (c *wsConn) SetReadDeadline(t time.Time) error {
	c.dm.Lock()
	c.deadline = t
	close(c.wake)
	c.wake = make(chan struct{})
	c.dm.Unlock()
	return nil
}

func (c *wsConn) SetWriteDeadline(t time.Time) error {
	return c.conn.SetWriteDeadline(t)
}
