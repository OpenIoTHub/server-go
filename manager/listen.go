package manager

import (
	"crypto/tls"
	"fmt"
	"github.com/OpenIoTHub/server-go/config"
	"github.com/xtaci/kcp-go"
	"golang.org/x/crypto/acme/autocert"
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

var autocertManager = &autocert.Manager{
	Prompt: autocert.AcceptTOS,
	//HostPolicy: func(_ context.Context, host string) error { return nil },
}

func (sess *SessionsManager) RunKCP() {
	listener, err := kcp.ListenWithOptions(fmt.Sprintf(":%d", config.ConfigMode.Common.KcpPort), nil, 10, 3)
	if err != nil {
		log.Println(err)
		return
	}
	sess.kcpListenerHdl(listener)
}

func (sess *SessionsManager) RunTCP() {
	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", config.ConfigMode.Common.TcpPort))
	if err != nil {
		log.Println(err)
		return
	}
	sess.listenerHdl(listener)
}

func (sess *SessionsManager) RunTLS() {
	//_, err := os.Stat(config.ConfigMode.Security.TlsCertFilePath)
	//if err != nil {
	//	log.Printf("warning:File Path:%s Not Exist! So tls server NOT Available!", config.ConfigMode.Security.TlsCertFilePath)
	//	return
	//}
	//_, err = os.Stat(config.ConfigMode.Security.TlsKeyFilePath)
	//if err != nil {
	//	log.Printf("warning:File Path:%s Not Exist!  So tls server NOT Available!", config.ConfigMode.Security.TlsKeyFilePath)
	//	return
	//}
	//cer, err := tls.LoadX509KeyPair(config.ConfigMode.Security.TlsCertFilePath, config.ConfigMode.Security.TlsKeyFilePath)
	////cer, err := tls.LoadX509KeyPair("./cert.pem", "./key.pem")
	//if err != nil {
	//	log.Println(err)
	//	return
	//}
	//tlsConfig := &tls.Config{Certificates: []tls.Certificate{cer}}
	tlsConfig := autocertManager.TLSConfig()
	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", config.ConfigMode.Common.TlsPort))
	if err != nil {
		log.Println(err)
		return
	}
	// 先计入并发再握手。否则握手的 90 秒内连接不占名额，半开连接可以堆过上限。
	sess.listenerHdl(&tlsHandshakeListener{
		Listener: sess.guard.wrapListener(listener),
		config:   tlsConfig,
		timeout:  tlsHandshakeTimeout,
	})
}

// http(s)代理端口监听
func (sess *SessionsManager) StartHttpListenAndServ() {
	//dir := file.CacheDir()
	//if err := os.MkdirAll(dir, 0700); err != nil {
	//	log.Printf("没有使用缓存目录来存放https证书: %v", err)
	//} else {
	//	autocertManager.Cache = autocert.DirCache(dir)
	//}

	go func() {
		handler := autocertManager.HTTPHandler(sess)
		addr := fmt.Sprintf(":%d", config.ConfigMode.Common.HttpPort)
		log.Printf("请访问浏览器访问http://127.0.0.1:%d/查看管理界面\n", config.ConfigMode.Common.HttpPort)
		if err := sess.serveHTTP(addr, handler, nil); err != nil {
			log.Println(err.Error())
			log.Printf("%d端口被占用，请访问http://127.0.0.1:1083/\n", config.DefaultHttpPort)
			if err = sess.serveHTTP(":1083", handler, nil); err != nil {
				log.Println(err.Error())
			}
		}
	}()

	go func() {
		tlsConfig := autocertManager.TLSConfig()
		addr := fmt.Sprintf(":%d", config.ConfigMode.Common.HttpsPort)
		if err := sess.serveHTTP(addr, sess, tlsConfig); err != nil {
			log.Println(err.Error())
			log.Println("1443端口被占用，请访问https://127.0.0.1:1443/")
			if err = sess.serveHTTP(":1443", sess, tlsConfig); err != nil {
				log.Println(err.Error())
			}
		}
	}()
}

func (sess *SessionsManager) serveHTTP(addr string, handler http.Handler, tlsConfig *tls.Config) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return sess.serveOn(ln, handler, tlsConfig)
}

// serveOn 在 ln 上提供 HTTP 或 HTTPS。
// 并发计数包在 TCP 上，TLS 留在最外层：net/http 只在拿到 *tls.Conn 时才按 ALPN 启用 HTTP/2。
// 再套一层的话，浏览器协商到 h2 之后仍会收到 HTTP/1.1，HTTPS 页面打不开，HTTP 却正常。
func (sess *SessionsManager) serveOn(ln net.Listener, handler http.Handler, tlsConfig *tls.Config) error {
	ln = sess.guard.wrapListener(ln)
	if tlsConfig != nil {
		ln = &tlsHandshakeListener{Listener: ln, config: tlsConfig, timeout: tlsHandshakeTimeout}
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		IdleTimeout:       httpIdleTimeout,
		MaxHeaderBytes:    httpMaxHeaderBytes,
	}
	return server.Serve(ln)
}

// /////////////////////////
// ////
// ////  Listenner处理
// ////
// /////////////////////////
func (sess *SessionsManager) listenerHdl(listener net.Listener) {
	defer listener.Close()
	for {
		conn, err := listener.Accept()
		if err != nil {
			log.Println(err.Error())
			time.Sleep(50 * time.Millisecond)
			continue
		}
		prepareAccepted(conn)
		go sess.connHdl(conn)
	}
}

func (sess *SessionsManager) kcpListenerHdl(listener *kcp.Listener) {
	defer listener.Close()
	for {
		conn, err := listener.AcceptKCP()
		if err != nil {
			log.Println(err.Error())
			time.Sleep(50 * time.Millisecond)
			continue
		}
		conn.SetStreamMode(true)
		conn.SetWriteDelay(false)
		conn.SetNoDelay(0, 40, 2, 1)
		conn.SetWindowSize(1024, 1024)
		conn.SetMtu(1472)
		conn.SetACKNoDelay(true)
		go sess.connHdl(conn)
	}
}

// tlsHandshakeListener 给 TLS 握手加上时限，避免客户端连上后不完成握手。
// 握手在独立协程里进行，接受循环不会被一条慢握手堵住，后面的连接才能立刻计入并发上限。
type tlsHandshakeListener struct {
	net.Listener
	config  *tls.Config
	timeout time.Duration

	once      sync.Once
	ready     chan net.Conn
	done      chan struct{}
	mu        sync.Mutex
	acceptErr error
}

func (l *tlsHandshakeListener) Accept() (net.Conn, error) {
	l.once.Do(l.start)
	select {
	case conn := <-l.ready:
		return conn, nil
	case <-l.done:
		select {
		case conn := <-l.ready:
			return conn, nil
		default:
			return nil, l.errOrClosed()
		}
	}
}

func (l *tlsHandshakeListener) errOrClosed() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.acceptErr != nil {
		return l.acceptErr
	}
	return net.ErrClosed
}

func (l *tlsHandshakeListener) start() {
	l.ready = make(chan net.Conn)
	l.done = make(chan struct{})
	go func() {
		defer close(l.done)
		for {
			raw, err := l.Listener.Accept()
			if err != nil {
				l.mu.Lock()
				l.acceptErr = err
				l.mu.Unlock()
				return
			}
			go l.handshake(raw)
		}
	}()
}

func (l *tlsHandshakeListener) handshake(raw net.Conn) {
	prepareAccepted(raw)
	if err := raw.SetDeadline(time.Now().Add(l.timeout)); err != nil {
		_ = raw.Close()
		return
	}
	tlsConn := tls.Server(raw, l.config)
	if err := tlsConn.Handshake(); err != nil {
		_ = raw.Close()
		return
	}
	_ = tlsConn.SetDeadline(time.Time{})
	select {
	case l.ready <- tlsConn:
	case <-l.done:
		_ = tlsConn.Close()
	}
}
