package session

import (
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenIoTHub/utils/models"
	"github.com/OpenIoTHub/utils/msg"
	"github.com/libp2p/go-yamux"
)

type closeProbe struct {
	net.Conn
	closed atomic.Bool
}

func (c *closeProbe) Close() error {
	c.closed.Store(true)
	if c.Conn != nil {
		return c.Conn.Close()
	}
	return nil
}

func (c *closeProbe) Read(b []byte) (int, error)  { return 0, io.EOF }
func (c *closeProbe) Write(b []byte) (int, error) { return len(b), nil }

func TestWorkConnTimeoutDropsLateConn(t *testing.T) {
	old := workConnTimeout
	workConnTimeout = 40 * time.Millisecond
	t.Cleanup(func() { workConnTimeout = old })

	client, server := net.Pipe()
	defer client.Close()
	s := New("run", "linux", "arm64", "t", "token", true, server, nil)
	defer s.Shutdown()
	go func() {
		_, _ = msg.ReadMsg(client)
	}()

	_, err := s.GetNewWorkConn()
	if err == nil || err.Error() != "获取WorkConn超时" {
		t.Fatalf("got %v", err)
	}
	late := &closeProbe{}
	if s.DeliverWorkConn(late) {
		t.Fatal("超时后的工作连接不应再交给下一次请求")
	}
	if !late.closed.Load() {
		t.Fatal("无人等待时工作连接没有关闭")
	}
}

func TestSecretMatch(t *testing.T) {
	s := New("run", "", "", "", "secret-token", true, nil, nil)
	if !s.SecretMatches("secret-token") {
		t.Fatal("相同 Secret 应通过")
	}
	if s.SecretMatches("secret-tokem") || s.SecretMatches("") || s.SecretMatches("secret-token-x") {
		t.Fatal("不同 Secret 不应通过")
	}
}

func TestRequestNewWorkConnClosesStream(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	gw, err := yamux.Server(serverConn, yamux.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()
	mux, err := yamux.Client(clientConn, yamux.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer mux.Close()

	got := make(chan error, 1)
	go func() {
		st, err := gw.AcceptStream()
		if err != nil {
			got <- err
			return
		}
		defer st.Close()
		raw, err := msg.ReadMsg(st)
		if err != nil {
			got <- err
			return
		}
		if _, ok := raw.(*models.RequestNewWorkConn); !ok {
			got <- errors.New("unexpected message")
			return
		}
		got <- nil
	}()

	s := New("run", "", "", "", "tok", false, clientConn, mux)
	if err := s.requestNewWorkConn(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("网关没有读到 RequestNewWorkConn")
	}
	deadline := time.Now().Add(time.Second)
	for mux.NumStreams() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := mux.NumStreams(); n != 0 {
		t.Fatalf("yamux 流没有释放，剩余 %d", n)
	}
}

func TestDisableMuxSurvivesNilGatewaySession(t *testing.T) {
	s := New("run", "", "", "", "tok", true, nil, nil)
	if !s.Alive() {
		t.Fatal("DisableMuxer 会话在主连接关闭前应保持在线")
	}
	s.Shutdown()
	if s.Alive() {
		t.Fatal("Shutdown 后会话仍显示在线")
	}
}
