package manager

import (
	"net"
	"sync"
	"time"
)

const (
	maxRunIDLen        = 256
	maxTokenLen        = 16 * 1024
	maxMetaLen         = 128
	maxDomainLen       = 253
	maxRemoteIPLen     = 256
	maxCredentialLen   = 256
	maxDescriptionLen  = 1024
	httpMaxHeaderBytes = 1 << 20
)

var (
	firstMessageTimeout         = 30 * time.Second
	firstMessageMaxBytes  int64 = 256 * 1024
	tlsHandshakeTimeout         = 90 * time.Second
	newSubSessionTimeout        = 10 * time.Second
	checkStatusTimeout          = 5 * time.Second
	httpReadHeaderTimeout       = 10 * time.Second
	httpIdleTimeout             = 90 * time.Second
	httpResponseTimeout         = 120 * time.Second
	tcpKeepAlivePeriod          = 30 * time.Second
	maxTotalConns               = 8192
	maxConnsPerIP               = 256
)

// connGuard 限制同时存在的外部连接数，避免半开连接占满文件描述符。
type connGuard struct {
	once  sync.Once
	mu    sync.Mutex
	total int
	perIP map[string]int
}

func (g *connGuard) init() {
	g.once.Do(func() {
		g.perIP = make(map[string]int)
	})
}

// track 把 conn 计入并发。超限时关闭 conn 并返回 nil。
// 已经计入的连接（包括包在 TLS 里的）原样返回，避免握手前后各计一次。
func (g *connGuard) track(conn net.Conn) net.Conn {
	if conn == nil {
		return nil
	}
	if alreadyTracked(conn) {
		return conn
	}
	g.init()
	ip := remoteIP(conn.RemoteAddr())
	g.mu.Lock()
	if g.total >= maxTotalConns || g.perIP[ip] >= maxConnsPerIP {
		g.mu.Unlock()
		_ = conn.Close()
		return nil
	}
	g.total++
	g.perIP[ip]++
	g.mu.Unlock()
	return &trackedConn{Conn: conn, release: func() { g.release(ip) }}
}

func alreadyTracked(conn net.Conn) bool {
	for conn != nil {
		if _, ok := conn.(*trackedConn); ok {
			return true
		}
		type netConner interface{ NetConn() net.Conn }
		nc, ok := conn.(netConner)
		if !ok {
			return false
		}
		next := nc.NetConn()
		if next == conn {
			return false
		}
		conn = next
	}
	return false
}

func (g *connGuard) release(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.total--
	if g.total < 0 {
		g.total = 0
	}
	g.perIP[ip]--
	if g.perIP[ip] <= 0 {
		delete(g.perIP, ip)
	}
}

func (g *connGuard) wrapListener(ln net.Listener) net.Listener {
	return &guardedListener{Listener: ln, guard: g}
}

type trackedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *trackedConn) Close() error {
	c.once.Do(func() {
		if c.release != nil {
			c.release()
		}
	})
	return c.Conn.Close()
}

type guardedListener struct {
	net.Listener
	guard *connGuard
}

func (l *guardedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		prepareAccepted(conn)
		wrapped := l.guard.track(conn)
		if wrapped == nil {
			continue
		}
		return wrapped, nil
	}
}

func prepareAccepted(conn net.Conn) {
	tc, ok := conn.(*net.TCPConn)
	if !ok {
		return
	}
	_ = tc.SetKeepAlive(true)
	_ = tc.SetKeepAlivePeriod(tcpKeepAlivePeriod)
	_ = tc.SetNoDelay(true)
}

func remoteIP(addr net.Addr) string {
	if addr == nil {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil || host == "" {
		if addr.String() == "" {
			return "unknown"
		}
		return addr.String()
	}
	return host
}
