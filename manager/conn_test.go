package manager

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/OpenIoTHub/server-go/config"
	"github.com/OpenIoTHub/server-go/session"
	"github.com/OpenIoTHub/utils/models"
	"github.com/OpenIoTHub/utils/msg"
	"github.com/golang-jwt/jwt/v5"
	"github.com/libp2p/go-yamux"
)

func signToken(t *testing.T, key, runID, perm string) string {
	t.Helper()
	claims := &models.TokenClaims{
		RunId:      runID,
		Permission: []string{perm},
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func TestGuardPerIP(t *testing.T) {
	old := maxConnsPerIP
	maxConnsPerIP = 2
	t.Cleanup(func() { maxConnsPerIP = old })

	var g connGuard
	addr := &net.TCPAddr{IP: net.ParseIP("203.0.113.9"), Port: 9}
	var conns []net.Conn
	for i := 0; i < 2; i++ {
		c1, c2 := net.Pipe()
		conns = append(conns, c1)
		wrapped := &addrConn{Conn: c2, addr: addr}
		tracked := g.track(wrapped)
		if tracked == nil {
			t.Fatalf("第 %d 条连接被拒绝", i+1)
		}
		conns = append(conns, tracked)
	}
	c1, c2 := net.Pipe()
	defer c1.Close()
	if g.track(&addrConn{Conn: c2, addr: addr}) != nil {
		t.Fatal("超过单 IP 上限的连接应被拒绝")
	}
	for _, c := range conns {
		_ = c.Close()
	}
	c1, c2 = net.Pipe()
	defer c1.Close()
	if g.track(&addrConn{Conn: c2, addr: addr}) == nil {
		t.Fatal("关闭后应能重新接受连接")
	}
}

type addrConn struct {
	net.Conn
	addr net.Addr
}

func (c *addrConn) RemoteAddr() net.Addr { return c.addr }

func TestDisableMuxLoginAndWorkConn(t *testing.T) {
	const key = "test-login-key"
	const runID = "gateway-1"
	config.ConfigMode.Security.LoginKey = key
	config.VerifyGatewayToken = false
	token := signToken(t, key, runID, models.PermissionGatewayLogin)

	sm := &SessionsManager{Session: map[string]*session.Session{}}
	ctrlClient, ctrlServer := net.Pipe()
	defer ctrlClient.Close()
	go sm.connHdl(ctrlServer)

	if err := msg.WriteMsg(ctrlClient, &models.GatewayLogin{
		Token:        token,
		Os:           "linux",
		Arch:         "arm64",
		Version:      "test",
		DisableMuxer: true,
	}); err != nil {
		t.Fatal(err)
	}
	gotReq := make(chan struct{}, 1)
	go func() {
		for {
			raw, err := msg.ReadMsg(ctrlClient)
			if err != nil {
				return
			}
			if _, ok := raw.(*models.RequestNewWorkConn); ok {
				select {
				case gotReq <- struct{}{}:
				default:
				}
			}
		}
	}()

	var gw *session.Session
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s, err := sm.GetSessionByID(runID)
		if err == nil {
			gw = s
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if gw == nil {
		t.Fatal("DisableMuxer 登录后会话不应被当成断线删掉")
	}

	badClient, badServer := net.Pipe()
	go sm.connHdl(badServer)
	if err := msg.WriteMsg(badClient, &models.GatewayWorkConn{RunId: runID, Secret: "wrong", Version: "t"}); err != nil {
		t.Fatal(err)
	}
	_ = badClient.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := badClient.Read(make([]byte, 1)); err == nil {
		t.Fatal("Secret 不匹配的工作连接应被关闭")
	}

	done := make(chan error, 1)
	go func() {
		conn, err := gw.GetNewWorkConn()
		if conn != nil {
			_ = conn.Close()
		}
		done <- err
	}()
	select {
	case <-gotReq:
	case <-time.After(2 * time.Second):
		t.Fatal("没有向网关写出 RequestNewWorkConn")
	}
	goodClient, goodServer := net.Pipe()
	defer goodClient.Close()
	go sm.connHdl(goodServer)
	if err := msg.WriteMsg(goodClient, &models.GatewayWorkConn{RunId: runID, Secret: token, Version: "t"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("正确的工作连接没有交付")
	}

	_ = ctrlClient.Close()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := sm.GetSessionByID(runID); err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("主连接关闭后会话仍留在表里")
}

func TestOpenIoTHubRejectsNoneAlg(t *testing.T) {
	config.ConfigMode.Security.LoginKey = "test-login-key"
	header := "eyJhbGciOiJub25lIn0" // {"alg":"none"}
	body := "eyJSdW5JZCI6IngiLCJQZXJtaXNzaW9uIjpbIm9wZW5pb3RodWIiXX0"
	token := header + "." + body + "."
	if _, err := decodeSignedToken(config.ConfigMode.Security.LoginKey, token); err == nil {
		t.Fatal("alg=none 的访问端 token 不应通过")
	}
	signed := signToken(t, config.ConfigMode.Security.LoginKey, "x", models.PermissionOpenIoTHubLogin)
	claims, err := decodeSignedToken(config.ConfigMode.Security.LoginKey, signed)
	if err != nil {
		t.Fatal(err)
	}
	if !claims.IfContainPermission(models.PermissionOpenIoTHubLogin) {
		t.Fatal("合法 token 应包含 openiothub 权限")
	}
}

func TestRedisPoolIdleTimeout(t *testing.T) {
	pool := newRedisPool()
	if pool.IdleTimeout != 120*time.Second {
		t.Fatalf("IdleTimeout = %s，空闲连接会立刻过期或永不回收", pool.IdleTimeout)
	}
	if pool.MaxActive <= 0 {
		t.Fatal("Redis 连接池不应无限扩张")
	}
}

func TestMuxAccessLoginBridgesWorkConn(t *testing.T) {
	const key = "test-login-key"
	const runID = "gateway-mux"
	config.ConfigMode.Security.LoginKey = key
	config.VerifyGatewayToken = false
	gatewayToken := signToken(t, key, runID, models.PermissionGatewayLogin)
	accessToken := signToken(t, key, runID, models.PermissionOpenIoTHubLogin)

	sm := &SessionsManager{Session: map[string]*session.Session{}}
	gwClient, gwServer := net.Pipe()
	defer gwClient.Close()
	go sm.connHdl(gwServer)
	if err := msg.WriteMsg(gwClient, &models.GatewayLogin{
		Token:   gatewayToken,
		Os:      "linux",
		Arch:    "amd64",
		Version: "test",
	}); err != nil {
		t.Fatal(err)
	}
	gwMux, err := yamux.Server(gwClient, yamux.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer gwMux.Close()

	payload := make(chan string, 1)
	go func() {
		for {
			st, err := gwMux.AcceptStream()
			if err != nil {
				return
			}
			raw, err := msg.ReadMsg(st)
			_ = st.Close()
			if err != nil {
				return
			}
			if _, ok := raw.(*models.RequestNewWorkConn); !ok {
				continue
			}
			wc, ws := net.Pipe()
			go sm.connHdl(ws)
			if err := msg.WriteMsg(wc, &models.GatewayWorkConn{RunId: runID, Secret: gatewayToken, Version: "t"}); err != nil {
				return
			}
			_ = wc.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 32)
			n, err := wc.Read(buf)
			if err != nil {
				return
			}
			payload <- string(buf[:n])
			return
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := sm.GetSessionByID(runID); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("yamux 网关没有登记")
		}
		time.Sleep(10 * time.Millisecond)
	}

	accessClient, accessServer := net.Pipe()
	defer accessClient.Close()
	go sm.connHdl(accessServer)
	if err := msg.WriteMsg(accessClient, &models.OpenIoTHubLogin{
		Token:   accessToken,
		Os:      "ios",
		Arch:    "arm64",
		Version: "test",
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := msg.ReadMsg(accessClient)
	if err != nil {
		t.Fatal(err)
	}
	resp, ok := raw.(*models.CheckStatusResponse)
	if !ok || resp.Code != 0 {
		t.Fatalf("登录应答 = %#v", raw)
	}
	go func() {
		_, _ = accessClient.Write([]byte("hello-from-access"))
	}()
	select {
	case got := <-payload:
		if got != "hello-from-access" {
			t.Fatalf("桥接数据 = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("访问端数据没有桥接到工作连接")
	}
}

func TestSilentConnIsClosed(t *testing.T) {
	old := firstMessageTimeout
	firstMessageTimeout = 40 * time.Millisecond
	t.Cleanup(func() { firstMessageTimeout = old })
	sm := &SessionsManager{Session: map[string]*session.Session{}}
	client, server := net.Pipe()
	defer client.Close()
	go sm.connHdl(server)
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := client.Read(make([]byte, 1)); err == nil {
		t.Fatal("不发首条消息的连接应被关闭")
	}
}

func TestHostAndWebsocketHelpers(t *testing.T) {
	if got := hostWithoutPort("[2001:db8::1]:443"); got != "2001:db8::1" {
		t.Fatalf("ipv6 host = %q", got)
	}
	if got := hostWithoutPort("example.com:8080"); got != "example.com" {
		t.Fatalf("host = %q", got)
	}
	h := make(map[string][]string)
	h["Upgrade"] = []string{"WebSocket"}
	if !isWebsocket(h) {
		t.Fatal("应识别 WebSocket 升级")
	}
}

func selfSignedTLS(t *testing.T) *tls.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{
		Certificate: [][]byte{der},
		PrivateKey:  key,
	}}}
}

func TestTrackDoesNotDoubleCountTLS(t *testing.T) {
	old := maxConnsPerIP
	maxConnsPerIP = 1
	t.Cleanup(func() { maxConnsPerIP = old })

	var g connGuard
	left, right := net.Pipe()
	defer left.Close()
	addr := &net.TCPAddr{IP: net.ParseIP("203.0.113.8"), Port: 1}
	tracked := g.track(&addrConn{Conn: right, addr: addr})
	if tracked == nil {
		t.Fatal("第一条连接应被接受")
	}
	defer tracked.Close()
	if g.track(tls.Server(tracked, selfSignedTLS(t))) == nil {
		t.Fatal("包在 TLS 里的已计数连接不应再占名额")
	}
	g.mu.Lock()
	n := g.total
	g.mu.Unlock()
	if n != 1 {
		t.Fatalf("并发计数 = %d，握手前后被各计了一次", n)
	}
}

func TestTLSHandshakeCountsBeforeCompletion(t *testing.T) {
	old := maxConnsPerIP
	maxConnsPerIP = 1
	t.Cleanup(func() { maxConnsPerIP = old })

	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var g connGuard
	ln := &tlsHandshakeListener{
		Listener: g.wrapListener(raw),
		config:   selfSignedTLS(t),
		timeout:  400 * time.Millisecond,
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	c1, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	deadline := time.Now().Add(time.Second)
	for {
		g.mu.Lock()
		n := g.total
		g.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("第一条连接在握手完成前没有占住名额")
		}
		time.Sleep(5 * time.Millisecond)
	}

	c2, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	_ = c2.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	_, err = c2.Read(make([]byte, 1))
	var ne net.Error
	if err == nil || (errors.As(err, &ne) && ne.Timeout()) {
		t.Fatalf("握手尚未结束时，同一 IP 的第二条连接应被立刻关闭: %v", err)
	}

	_ = c1.SetReadDeadline(time.Now().Add(time.Second))
	_, err = c1.Read(make([]byte, 1))
	ne = nil
	if err == nil || (errors.As(err, &ne) && ne.Timeout()) {
		t.Fatalf("超时的 TLS 握手应关闭连接: %v", err)
	}

	deadline = time.Now().Add(time.Second)
	for {
		g.mu.Lock()
		n := g.total
		g.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("握手超时后名额没有释放")
		}
		time.Sleep(5 * time.Millisecond)
	}

	c3, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close()
	_ = c3.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	_, err = c3.Read(make([]byte, 1))
	ne = nil
	if err == nil || !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("名额释放后新连接不应立刻被关掉: %v", err)
	}
}

func TestReplacedSessionClosesOldConn(t *testing.T) {
	sm := &SessionsManager{Session: map[string]*session.Session{}}
	oldClient, oldServer := net.Pipe()
	defer oldClient.Close()
	first := session.New("run-replace", "linux", "amd64", "t", "tok", true, oldServer, nil)
	sm.SetSession(first.Id, first)

	newClient, newServer := net.Pipe()
	defer newClient.Close()
	second := session.New(first.Id, "linux", "amd64", "t", "tok", true, newServer, nil)
	sm.SetSession(second.Id, second)
	defer second.Shutdown()

	_ = oldClient.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := oldClient.Read(make([]byte, 1)); err == nil {
		t.Fatal("被顶替的旧会话应关闭主连接")
	}
	got, err := sm.GetSessionByID(first.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got != second {
		t.Fatal("表里应是新会话")
	}
}
