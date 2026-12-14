package manager

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	stdio "io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	pb "github.com/OpenIoTHub/openiothub_grpc_api/pb-go/proto/server"
	"github.com/OpenIoTHub/server-go/config"
	"github.com/OpenIoTHub/server-go/imp/runtimeStorage/memImp"
	"github.com/OpenIoTHub/server-go/session"
	"github.com/OpenIoTHub/utils/models"
	"github.com/OpenIoTHub/utils/msg"
	"github.com/libp2p/go-yamux"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// proxyFixture 是一台带假网关的服务器：网关按 ConnectTCP / ConnectSTCP 连到本机目标，
// front 是反代的 HTTP 入口。
type proxyFixture struct {
	sm    *SessionsManager
	front *httptest.Server
}

const proxyTestRunID = "gateway-proxy"

func newProxyFixture(t *testing.T) *proxyFixture {
	t.Helper()
	sm := &SessionsManager{
		Session:                 map[string]*session.Session{},
		HttpProxyRuntimeStorage: memImp.NewRuntimeStorageMemImp(),
	}
	serverSide, gatewaySide := net.Pipe()
	serverMux, err := yamux.Client(serverSide, yamux.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	gatewayMux, err := yamux.Server(gatewaySide, yamux.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	sm.SetSession(proxyTestRunID, session.New(proxyTestRunID, "linux", "amd64", "t", "tok", false, serverSide, serverMux))
	go func() {
		for {
			stream, err := gatewayMux.AcceptStream()
			if err != nil {
				return
			}
			go fakeGatewayStream(stream)
		}
	}()
	front := httptest.NewServer(sm)
	t.Cleanup(func() {
		front.Close()
		sm.DelSession(proxyTestRunID)
		_ = gatewayMux.Close()
	})
	return &proxyFixture{sm: sm, front: front}
}

// fakeGatewayStream 实现网关对 ConnectTCP / ConnectSTCP 的处理：连上目标后裸转发，STCP 由网关做 TLS。
func fakeGatewayStream(stream net.Conn) {
	defer stream.Close()
	raw, err := msg.ReadMsg(stream)
	if err != nil {
		return
	}
	var target net.Conn
	switch m := raw.(type) {
	case *models.ConnectTCP:
		target, err = net.Dial("tcp", net.JoinHostPort(m.TargetIP, strconv.Itoa(m.TargetPort)))
	case *models.ConnectSTCP:
		target, err = tls.Dial("tcp", net.JoinHostPort(m.TargetIP, strconv.Itoa(m.TargetPort)), &tls.Config{InsecureSkipVerify: true})
	default:
		return
	}
	if err != nil {
		return
	}
	defer target.Close()
	done := make(chan struct{}, 2)
	go func() { _, _ = stdio.Copy(target, stream); done <- struct{}{} }()
	go func() { _, _ = stdio.Copy(stream, target); done <- struct{}{} }()
	<-done
}

// targetHandler 是"内网目标"：/hello 回固定文本；带 Upgrade 的请求切换协议后裸回显，
// 并把客户端提出的子协议原样选中。
func targetHandler(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Upgrade") == "" {
		fmt.Fprintf(w, "hello host=%s", r.Host)
		return
	}
	conn, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: %s\r\nConnection: Upgrade\r\nSec-WebSocket-Protocol: %s\r\n\r\n",
		r.Header.Get("Upgrade"), r.Header.Get("Sec-WebSocket-Protocol"))
	_ = rw.Flush()
	_, _ = stdio.Copy(conn, rw)
}

func (f *proxyFixture) mapTo(t *testing.T, domain string, target *httptest.Server, ifHttps bool) {
	t.Helper()
	addr := target.Listener.Addr().(*net.TCPAddr)
	if err := f.sm.AddOrUpdateHttpProxy(&HttpProxy{
		Domain:     domain,
		RunId:      proxyTestRunID,
		RemoteIP:   addr.IP.String(),
		RemotePort: addr.Port,
		IfHttps:    ifHttps,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *proxyFixture) get(t *testing.T, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("GET", f.front.URL+"/hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := stdio.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestProxyPlainTargetAndHostCase(t *testing.T) {
	f := newProxyFixture(t)
	target := httptest.NewServer(http.HandlerFunc(targetHandler))
	defer target.Close()
	f.mapTo(t, "Cam.Example.com", target, false)

	for _, host := range []string{"cam.example.com", "CAM.EXAMPLE.COM:8080", "cam.example.com."} {
		code, body := f.get(t, host)
		if code != 200 || body != "hello host="+host {
			t.Fatalf("Host %q → %d %q", host, code, body)
		}
	}
	if code, _ := f.get(t, "other.example.com"); code != http.StatusBadGateway {
		t.Fatalf("没有映射的域名 → %d", code)
	}
}

// 浏览器打开 https 会协商 h2。入口必须按 HTTP/2 把请求反代到目标；
// 协商成功后仍回 HTTP/1.1 时，页面打不开，强制 HTTP/1.1 或走明文 HTTP 却正常。
func TestHTTPSFrontSpeaksHTTP2(t *testing.T) {
	f := newProxyFixture(t)
	target := httptest.NewServer(http.HandlerFunc(targetHandler))
	defer target.Close()
	f.mapTo(t, "cam.example.com", target, false)

	cfg := selfSignedTLS(t)
	cfg.NextProtos = []string{"h2", "http/1.1"}
	addr := f.serveTLS(t, cfg)

	t.Run("http2", func(t *testing.T) {
		code, proto, body := getTLS(t, addr, "cam.example.com", true)
		if proto != "HTTP/2.0" {
			t.Fatalf("协议 = %s，浏览器在 HTTPS 上使用 HTTP/2", proto)
		}
		if code != 200 || body != "hello host=cam.example.com" {
			t.Fatalf("HTTP/2 → %d %q", code, body)
		}
	})
	t.Run("http1", func(t *testing.T) {
		code, proto, body := getTLS(t, addr, "cam.example.com", false)
		if proto != "HTTP/1.1" {
			t.Fatalf("协议 = %s", proto)
		}
		if code != 200 || body != "hello host=cam.example.com" {
			t.Fatalf("HTTP/1.1 → %d %q", code, body)
		}
	})
}

func (f *proxyFixture) serveTLS(t *testing.T, cfg *tls.Config) string {
	t.Helper()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- f.sm.serveOn(raw, f.sm, cfg) }()
	t.Cleanup(func() {
		_ = raw.Close()
		select {
		case <-errCh:
		case <-time.After(2 * time.Second):
		}
	})
	return raw.Addr().String()
}

func getTLS(t *testing.T, addr, host string, http2 bool) (int, string, string) {
	t.Helper()
	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetHTTP2(http2)
	next := []string{"http/1.1"}
	if http2 {
		next = []string{"h2", "http/1.1"}
	}
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true,
				NextProtos:         next,
			},
			ForceAttemptHTTP2: http2,
			Protocols:         &protos,
		},
	}
	var last error
	for i := 0; i < 50; i++ {
		req, err := http.NewRequest(http.MethodGet, "https://"+addr+"/hello", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := client.Do(req)
		if err != nil {
			last = err
			time.Sleep(20 * time.Millisecond)
			continue
		}
		body, _ := stdio.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, resp.Proto, string(body)
	}
	t.Fatal(last)
	return 0, "", ""
}

// IfHttps 的目标由网关做 TLS。服务器这一跳再做 TLS 的话，请求到不了目标。
func TestProxyTLSTarget(t *testing.T) {
	f := newProxyFixture(t)
	target := httptest.NewTLSServer(http.HandlerFunc(targetHandler))
	defer target.Close()
	f.mapTo(t, "tls.example.com", target, true)

	code, body := f.get(t, "tls.example.com")
	if code != 200 || body != "hello host=tls.example.com" {
		t.Fatalf("IfHttps 目标 → %d %q", code, body)
	}
}

// 协议升级透明转发：子协议由目标选定，升级后的字节（含非 UTF-8 的二进制）原样往返。
func TestProxyUpgradePassesThrough(t *testing.T) {
	for _, ifHttps := range []bool{false, true} {
		f := newProxyFixture(t)
		var target *httptest.Server
		if ifHttps {
			target = httptest.NewTLSServer(http.HandlerFunc(targetHandler))
		} else {
			target = httptest.NewServer(http.HandlerFunc(targetHandler))
		}
		f.mapTo(t, "ws.example.com", target, ifHttps)

		conn, err := net.Dial("tcp", f.front.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprint(conn, "GET /ws HTTP/1.1\r\nHost: ws.example.com\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"+
			"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Protocol: mqtt\r\n\r\n")
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("IfHttps=%t: %v", ifHttps, err)
		}
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("IfHttps=%t: 升级应答 = %d", ifHttps, resp.StatusCode)
		}
		if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != "mqtt" {
			t.Fatalf("IfHttps=%t: 子协议 = %q，目标选定的子协议没有传回客户端", ifHttps, got)
		}
		if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
			t.Fatalf("IfHttps=%t: Upgrade 头 = %q", ifHttps, resp.Header.Get("Upgrade"))
		}
		payload := []byte{0x82, 0x05, 0x00, 0xff, 0xfe, 0x80, 0x01}
		if _, err := conn.Write(payload); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(payload))
		if _, err := stdio.ReadFull(br, got); err != nil {
			t.Fatalf("IfHttps=%t: %v", ifHttps, err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("IfHttps=%t: 升级后的数据被改写: % x", ifHttps, got)
		}
		_ = conn.Close()
		target.Close()
	}
}

func grpcCtx(t *testing.T, key, runID string) context.Context {
	t.Helper()
	token := signToken(t, key, runID, models.PermissionOpenIoTHubLogin)
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("jwt", token))
}

// 域名映射归创建它的 RunId 所有：别的 RunId 不能用创建来覆盖，也不能读取、更新、删除。
func TestHTTPMappingOwnership(t *testing.T) {
	const key = "test-login-key"
	config.ConfigMode.Security.LoginKey = key
	sm := &SessionsManager{
		Session:                 map[string]*session.Session{},
		HttpProxyRuntimeStorage: memImp.NewRuntimeStorageMemImp(),
	}
	owner, other := grpcCtx(t, key, "run-owner"), grpcCtx(t, key, "run-other")
	mine := &pb.HTTPConfig{RunId: "run-owner", Domain: "Owned.example.com", RemoteIP: "192.168.1.2", RemotePort: 80, Password: "s3cret"}
	if _, err := sm.CreateOneHTTP(owner, mine); err != nil {
		t.Fatal(err)
	}

	denied := func(what string, err error) {
		t.Helper()
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("%s: 另一个 RunId 应被拒绝，得到 %v", what, err)
		}
		if !strings.Contains(err.Error(), "domain not owned by this run id: run-owner") {
			t.Fatalf("%s: 拒绝信息应带上当前属主 RunId，得到 %v", what, err)
		}
	}
	// 域名大小写不同也是同一条映射
	theirs := &pb.HTTPConfig{RunId: "run-other", Domain: "owned.EXAMPLE.com", RemoteIP: "10.0.0.9", RemotePort: 9}
	_, err := sm.CreateOneHTTP(other, theirs)
	denied("CreateOneHTTP", err)
	_, err = sm.UpdateOneHTTP(other, theirs)
	denied("UpdateOneHTTP", err)
	_, err = sm.DeleteOneHTTP(other, theirs)
	denied("DeleteOneHTTP", err)
	_, err = sm.GetOneHTTP(other, theirs)
	denied("GetOneHTTP", err)

	got, err := sm.GetOneHTTP(owner, &pb.HTTPConfig{RunId: "run-owner", Domain: "owned.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if got.RunId != "run-owner" || got.RemoteIP != "192.168.1.2" || got.Password != "s3cret" {
		t.Fatalf("映射被改动: %+v", got)
	}
	// 属主自己可以再次创建（覆盖）
	mine.RemotePort = 8080
	if _, err := sm.CreateOneHTTP(owner, mine); err != nil {
		t.Fatal(err)
	}
	if _, err := sm.DeleteOneHTTP(owner, mine); err != nil {
		t.Fatal(err)
	}
	if _, err := sm.CreateOneHTTP(other, theirs); err != nil {
		t.Fatalf("属主删除后别的 RunId 应能使用该域名: %v", err)
	}
}

// RunId 只是大小写不同时仍是同一个网关，可以改自己的映射，别的网关不行。
func TestHTTPMappingRunIDCase(t *testing.T) {
	const key = "test-login-key"
	config.ConfigMode.Security.LoginKey = key
	sm := &SessionsManager{
		Session:                 map[string]*session.Session{},
		HttpProxyRuntimeStorage: memImp.NewRuntimeStorageMemImp(),
	}
	owner := grpcCtx(t, key, "run-owner")
	cfg := &pb.HTTPConfig{RunId: "run-owner", Domain: "Case.example.com", RemoteIP: "192.168.1.2", RemotePort: 80}
	if _, err := sm.CreateOneHTTP(owner, cfg); err != nil {
		t.Fatal(err)
	}
	same := grpcCtx(t, key, "Run-Owner")
	if _, err := sm.UpdateOneHTTP(same, &pb.HTTPConfig{RunId: "Run-Owner", Domain: "case.example.com", RemoteIP: "192.168.1.9", RemotePort: 81}); err != nil {
		t.Fatalf("大小写不同的同一个 RunId 应能更新: %v", err)
	}
	got, err := sm.GetOneHTTP(same, &pb.HTTPConfig{Domain: "CASE.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if got.RemoteIP != "192.168.1.9" || got.RemotePort != 81 {
		t.Fatalf("映射没有按属主更新: %+v", got)
	}
}
