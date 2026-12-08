package controlsync

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// wsConn 的全部意义是「把一条 WS 连接伪装成字节流」。这里用一对真实
// gorilla 连接（httptest 起一个 upgrade 端点）来确定这件事真的成立 ——
// 只测自己的 buffer 逻辑证明不了它与 websocket 的边界处理对不对。
func newWSPair(t *testing.T) (client, server *websocket.Conn, cleanup func()) {
	t.Helper()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ready := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ready <- c
		<-r.Context().Done()
	}))
	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	c, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		srv.Close()
		t.Fatalf("dial: %v", err)
	}
	s := <-ready
	return c, s, func() {
		_ = c.Close()
		_ = s.Close()
		srv.Close()
	}
}

// 多条消息在字节流这一层必须无缝拼起来。上层（net/http）会一次字节读里
// 期待拿到任意长度；若消息边界处返回 0 字节，net/http 会把零长度读当成异常。
func TestWSConnReadConcatenatesMessages(t *testing.T) {
	client, server, cleanup := newWSPair(t)
	defer cleanup()
	rc := NewWSConn(server)

	go func() {
		for _, part := range []string{"GET /api/x HT", "TP/1.1\r\nHost: a\r", "\n\r\n"} {
			_ = client.WriteMessage(websocket.BinaryMessage, []byte(part))
		}
		_ = client.WriteMessage(websocket.BinaryMessage, []byte{})
		_ = client.Close()
	}()

	var got bytes.Buffer
	buf := make([]byte, 0, 64)
	tmp := make([]byte, 5) // 故意小于任一消息，逼出跨消息读
	for {
		n, err := rc.Read(tmp)
		got.Write(tmp[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			// 对端 Close 后 gorilla 报的是 CloseError，不是 io.EOF。
			if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
				break
			}
			if strings.Contains(err.Error(), "close") {
				break
			}
			t.Fatalf("read: %v", err)
		}
		_ = buf
	}
	want := "GET /api/x HTTP/1.1\r\nHost: a\r\n\r\n"
	if got.String() != want {
		t.Fatalf("读到的字节流 = %q，want %q", got.String(), want)
	}
}

// 一次 Write 必须落成一条完整消息：对端按消息读时不该看到半条。
func TestWSConnWriteIsOneMessage(t *testing.T) {
	client, server, cleanup := newWSPair(t)
	defer cleanup()
	wc := NewWSConn(client)

	payload := "hello relay"
	n, err := wc.Write([]byte(payload))
	if err != nil || n != len(payload) {
		t.Fatalf("write = (%d, %v)", n, err)
	}
	typ, data, err := server.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if typ != websocket.BinaryMessage || string(data) != payload {
		t.Fatalf("message = (%d, %q)，want (binary, %q)", typ, data, payload)
	}
}

// net/http 在 Hijack 前会用「过去」的读 deadline 打断它自己起的后台读。
// 这个 deadline 若落到 gorilla 上，gorilla 会永久缓存 read timeout，此后
// 这条中继通道的所有读都失败 —— 现场就是 relayed /ws 立刻断开、状态灯黄⇄红。
// 这里钉住：过去的读 deadline 只影响当次读，清掉后连接必须还能用。
func TestWSConnReadDeadlineDoesNotPoisonConn(t *testing.T) {
	client, server, cleanup := newWSPair(t)
	defer cleanup()
	rc := NewWSConn(server)

	type readResult struct {
		n   int
		err error
	}
	started := make(chan struct{})
	result := make(chan readResult, 1)
	go func() {
		buf := make([]byte, 32)
		close(started)
		n, err := rc.Read(buf)
		result <- readResult{n: n, err: err}
	}()
	<-started

	if err := rc.SetReadDeadline(time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	select {
	case r := <-result:
		if r.err == nil {
			t.Fatalf("读应当因过去的 deadline 超时，却返回 n=%d", r.n)
		}
		ne, ok := r.err.(net.Error)
		if !ok || !ne.Timeout() {
			t.Fatalf("读错误 = %v，want timeout", r.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("过去的读 deadline 没有打断挂起的读")
	}

	// net/http 随后会把 deadline 清掉再交还连接；此时读必须恢复正常。
	if err := rc.SetReadDeadline(time.Time{}); err != nil {
		t.Fatalf("clear read deadline: %v", err)
	}
	payload := "GET /api/app/models HTTP/1.1\r\n\r\n"
	if err := client.WriteMessage(websocket.BinaryMessage, []byte(payload)); err != nil {
		t.Fatalf("peer write: %v", err)
	}

	got := make([]byte, 0, len(payload))
	deadline := time.Now().Add(3 * time.Second)
	for len(got) < len(payload) && time.Now().Before(deadline) {
		buf := make([]byte, len(payload)-len(got))
		n, err := rc.Read(buf)
		got = append(got, buf[:n]...)
		if err != nil {
			t.Fatalf("清掉 deadline 后读失败: %v", err)
		}
	}
	if string(got) != payload {
		t.Fatalf("清掉 deadline 后读到 %q，want %q", got, payload)
	}
}
