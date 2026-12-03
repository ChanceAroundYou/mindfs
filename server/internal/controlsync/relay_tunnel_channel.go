package controlsync

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// channelBackoffMax 是数据通道重拨退避的上限。
//
// 它比控制通道的 ReconnectMax（30s）小得多，因为两者的代价不同：控制通道断了整条
// 隧道都不存在，多等一会儿无所谓；数据通道是每次请求都要用的热路径，池子缺一条就
// 少一份并发，退避太长的直接表现是「隧道明明在线，头几个请求却 503」。
const channelBackoffMax = 5 * time.Second

// nextChannelBackoff 返回下一次重拨前的等待：从 min 起翻倍，封顶 max。
//
// 必须指数退避而不是固定间隔：失败里混着「主控池子满了」（429）这种完全正常的
// 状态——主控已经有 IdleChannels 条通道时，多拨的那条一定会被拒。固定间隔会让
// 每条 worker 每秒都去撞一次门；指数退避把这种情况下的拨号速率压到可以忽略。
func nextChannelBackoff(cur, min, max time.Duration) time.Duration {
	if cur <= 0 {
		cur = min
	}
	next := cur * 2
	if next < min {
		next = min
	}
	if max > 0 && next > max {
		next = max
	}
	return next
}

// channelWorkers 决定并发服务多少条数据通道：min(IdleChannels, MaxChannels)。
// MaxChannels 是「同时存在的通道上限（含正在服务的）」，拨多了就绕过了它。
func channelWorkers(idle, max int) int {
	if idle <= 0 {
		return 1
	}
	if max > 0 && max < idle {
		return max
	}
	return idle
}

// serveOneChannel 拨一条数据通道，交给主控，然后服务到这条通道结束。
//
// 返回 nil 表示这条通道跑完了自己的那一份（服务过请求，或被主控正常收回）；
// 返回错误表示这次根本没跑起来，调用方应当退避后再试。
func (c *TunnelClient) serveOneChannel(ctx context.Context) error {
	conn, err := c.dialChannel(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	// 边控端这边把隧道回的字节当成一次 HTTP 连接的输入：一次性 listener 交出
	// 这一条连接，http.Server 用本机原来的 handler 服务它，服务完就退出。
	//
	// 必须等这条连接真的被服务完（server 读完响应后关掉它）才返回：Serve 只负责
	// 把连接交给一个 goroutine，它自己立刻就因为「没有第二条连接」返回了。
	// 早返回会让 defer conn.Close() 在响应还没写完时掐断隧道。
	//
	// **这里刻意不设 ReadHeaderTimeout。** 这条连接的正常状态就是「空闲地摆在主控
	// 的池子里等请求」，可能等上几分钟；按「读完请求头」的超时去掐它，等于每 30 秒
	// 杀掉一条健康通道。主控池子里于是留下死连接（它还以为是活的），边控端则立刻
	// 重拨 —— 两边叠加就是 2026-11-25 实测的每秒 460→833 次握手风暴，以及
	// 「隧道在线但每个请求都 502」。通道的寿命只有两个主人：主控借出去（用完关掉）
	// 和控制通道断开（sessionCtx 取消 → srv.Close）。
	var served atomic.Bool
	wrapped := &closeSignalConn{Conn: NewWSConn(conn), done: make(chan struct{})}
	srv := newChannelServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.Store(true)
		c.handler.ServeHTTP(w, r)
	}))
	go func() {
		select {
		case <-ctx.Done():
			_ = srv.Close()
		case <-wrapped.done:
		}
	}()
	// Serve 只在一件事上返回错误：第二条连接取不到（一次性 listener 的正常结局）。
	_ = srv.Serve(&oneShotListener{conn: wrapped})
	select {
	case <-ctx.Done():
		return nil
	case <-wrapped.done:
	}
	if !served.Load() {
		// 主控建好又立刻收回：要么 HasRoom/Attach 撞了窗口，要么对端压根没打算用。
		// 一次请求都没派过来还无条件立刻重拨，就是热循环的另一半。
		return errChannelUnused
	}
	return nil
}

// errChannelUnused 表示一条数据通道从头到尾没服务过任何请求。
var errChannelUnused = errors.New("controlsync: relay channel closed before serving a request")

// newChannelServer 是数据通道上那个 http.Server 的唯一构造点。
//
// 三个超时**全部为零**，每一条都是有意为之：
//   - ReadHeaderTimeout：通道的正常状态是空闲等待，不是「马上就有请求」。
//   - ReadTimeout / WriteTimeout：一次请求可能跑很久（大文件下载、WS 会话流），
//     它们的寿命由请求本身与客户端决定。
func newChannelServer(handler http.Handler) *http.Server {
	return &http.Server{Handler: handler}
}

func (c *TunnelClient) dialChannel(ctx context.Context) (*websocket.Conn, error) {
	base, err := url.Parse(c.opts.PrimaryURL)
	if err != nil {
		return nil, err
	}
	target := *base
	toWSScheme(&target)
	target.Path = joinSyncPath(base.Path, "/api/control-sync/relay/channel")
	q := target.Query()
	q.Set("instance_id", c.opts.InstanceID)
	q.Set("role", c.opts.Role)
	target.RawQuery = q.Encode()

	header := http.Header{}
	req := &http.Request{Method: http.MethodGet, URL: &target, Header: header}
	if err := SignSyncRequest(req, c.opts.Token, c.opts.InstanceID, []byte(target.RawQuery), time.Now()); err != nil {
		return nil, err
	}
	dialer, err := c.websocketDialer(base)
	if err != nil {
		return nil, err
	}
	conn, resp, err := dialer.DialContext(ctx, target.String(), header)
	if err != nil {
		// 状态码是关键证据：429 是「池子满了」（正常，退避即可），403/409 是
		// 「这台机器不该在这里」（被踢 / 没有控制通道）。只报 bad handshake 的话
		// 日志里两者长得一模一样。
		if resp != nil {
			return nil, fmt.Errorf("controlsync: relay channel dial: %w (status %d)", err, resp.StatusCode)
		}
		return nil, fmt.Errorf("controlsync: relay channel dial: %w", err)
	}
	return conn, nil
}

func (c *TunnelClient) report(err error) {
	if err == nil || c.opts.OnError == nil {
		return
	}
	c.mu.Lock()
	c.status.LastError = err.Error()
	c.status.LastErrorAt = time.Now().UTC().Format(time.RFC3339)
	c.mu.Unlock()
	c.opts.OnError(err)
}

// oneShotListener 只交出一条连接，之后 Serve 立刻返回。
//
// 这是把「一条现成连接」接进 net/http 的最小代价：不需要伪造一整个 TCP 监听。
//
// **第二次 Accept 必须直接返回错误，不能阻塞。** serveOneChannel 依赖
// srv.Serve 在请求处理完之后返回，才能去拨下一条通道；如果这里挂在
// `<-l.done` 上等 Close，而 Close 只由 Serve 返回后才触发（onceCloseListener
// 的 defer），两边互等 → 这条通道永远不归还、也永远不补新的，
// 隧道在 IdleChannels 次请求之后永久失效（表现为 502，且没有任何日志）。
type oneShotListener struct {
	conn net.Conn
	once sync.Once
}

func (l *oneShotListener) Accept() (net.Conn, error) {
	var out net.Conn
	taken := false
	l.once.Do(func() {
		out = l.conn
		taken = true
	})
	if taken {
		return out, nil
	}
	return nil, net.ErrClosed
}

func (l *oneShotListener) Close() error   { return nil }
func (l *oneShotListener) Addr() net.Addr { return tunnelAddr{} }

// closeSignalConn 在 net.Conn 被关闭时关掉 done，用来等「这条通道上的请求真的
// 结束了」。Serve 把连接交出去就返回了，不提供这个信号。
type closeSignalConn struct {
	net.Conn
	once sync.Once
	done chan struct{}
}

func (c *closeSignalConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.done) })
	return err
}

type tunnelAddr struct{}

func (tunnelAddr) Network() string { return "relay" }
func (tunnelAddr) String() string  { return "relay" }
