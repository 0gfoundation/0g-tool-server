package exa

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// newConnTest returns a client that reaches an HTTP/2 server through a proxy.
// The server takes delay to answer.
func newConnTest(t *testing.T, delay *atomic.Int64) (*Client, *proxy) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Proto != "HTTP/2.0" {
			t.Errorf("request over %s", r.Proto)
		}
		time.Sleep(time.Duration(delay.Load()))
		_, _ = io.WriteString(w, `{"results":[{"title":"A","url":"https://a.example/","text":"body"}],"statuses":[{"status":"success"}]}`)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	p := newProxy(t, srv.Listener.Addr().String())
	c, err := New("https://"+p.addr, "test-key")
	if err != nil {
		t.Fatal(err)
	}
	for _, client := range []*http.Client{c.http, c.fetch} {
		transport := client.Transport.(*http.Transport)
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // the test server's own certificate
		t.Cleanup(transport.CloseIdleConnections)
	}
	return c, p
}

func search(c *Client) error {
	_, err := c.Search(context.Background(), "x")
	return err
}

func fetch(c *Client) error {
	_, err := c.Fetch(context.Background(), "https://a.example/", 100)
	return err
}

// TestDeadConnection checks that a connection that silently stops working is
// replaced: nothing tells the client, so only its own pings can notice.
func TestDeadConnection(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		request func(*Client) error
		timeout time.Duration
	}{"search": {search, searchPingTimeout}, "contents": {fetch, fetchPingTimeout}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, proxy := newConnTest(t, new(atomic.Int64))
			for range 2 {
				if err := c.request(client); err != nil {
					t.Fatal(err)
				}
			}
			if n := proxy.accepted.Load(); n != 1 {
				t.Fatalf("%d connections, want one for both requests", n)
			}
			proxy.dropped.Store(1)
			time.Sleep(pingAfter + c.timeout + time.Second)
			if err := c.request(client); err != nil {
				t.Error(err)
			}
			if n := proxy.accepted.Load(); n != 2 {
				t.Errorf("%d connections, want a second one", n)
			}
		})
	}
}

// TestStall checks that contents that take long survive a network that stops
// for a moment, which costs the searches their connection.
func TestStall(t *testing.T) {
	t.Parallel()
	var delay atomic.Int64
	client, proxy := newConnTest(t, &delay)
	if err := fetch(client); err != nil {
		t.Fatal(err)
	}
	delay.Store(int64(pingAfter + 3*time.Second))
	time.AfterFunc(pingAfter/2, func() { proxy.stalled.Store(true) })
	time.AfterFunc(pingAfter+3*time.Second, func() { proxy.stalled.Store(false) })
	if err := fetch(client); err != nil {
		t.Error(err)
	}
	if n := proxy.accepted.Load(); n != 1 {
		t.Errorf("%d connections, want 1", n)
	}
}

// proxy passes connections on to a server. The first dropped ones stay open but
// everything sent on them, in either direction, is lost. While stalled, everything
// waits.
type proxy struct {
	addr              string
	accepted, dropped atomic.Int64
	stalled           atomic.Bool
}

func newProxy(t *testing.T, server string) *proxy {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	p := &proxy{addr: l.Addr().String()}
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			n := p.accepted.Add(1)
			backend, err := net.Dial("tcp", server)
			if err != nil {
				client.Close()
				continue
			}
			go p.pass(n, client, backend)
			go p.pass(n, backend, client)
		}
	}()
	return p
}

func (p *proxy) pass(n int64, from, to net.Conn) {
	defer from.Close()
	defer to.Close()
	buf := make([]byte, 32<<10)
	for {
		k, err := from.Read(buf)
		if err != nil {
			return
		}
		for p.stalled.Load() {
			time.Sleep(10 * time.Millisecond)
		}
		if n <= p.dropped.Load() {
			continue
		}
		if _, err := to.Write(buf[:k]); err != nil {
			return
		}
	}
}
