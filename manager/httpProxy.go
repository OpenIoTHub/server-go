package manager

import (
	"context"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// 服务结构
type HttpProxy struct {
	Domain           string
	RunId            string
	RemoteIP         string
	RemotePort       int
	UserName         string
	Password         string
	IfHttps          bool
	Description      string
	RemotePortStatus bool
}

func (hp *HttpProxy) UpdateRemotePortStatus() {
	var online bool
	if hp.IfHttps {
		online, _ = SessionsCtl.CheckRemoteStatus("tls", hp.RunId, hp.RemoteIP, hp.RemotePort)
	} else {
		online, _ = SessionsCtl.CheckRemoteStatus("tcp", hp.RunId, hp.RemoteIP, hp.RemotePort)
	}
	hp.RemotePortStatus = online
}

//监听服务
//type Handle struct{}

func (sm *SessionsManager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := hostWithoutPort(r.Host)
	log.Printf("http %s %s %s", r.Method, host, r.URL.Path)
	hostInfo, err := sm.GetOneHttpProxy(host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if hostInfo.UserName != "" || hostInfo.Password != "" {
		if u, p, ok := r.BasicAuth(); !ok || u != hostInfo.UserName || p != hostInfo.Password {
			w.Header().Set("WWW-Authenticate", `Basic realm="Dotcoo User Login"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}

	// 到目标的这一跳总是明文 HTTP。IfHttps 时 TLS 由网关对目标完成（ConnectSTCP）；
	// 这里再用 https，Transport 会在网关的 TLS 里面再握一次手，请求永远到不了目标。
	// Host 只用来给请求定址，真正的目标由 dialTarget 按映射决定。
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: r.Host})
	transport := &http.Transport{
		// 隧道必须直达网关。读取 HTTP_PROXY 会把请求送去环境里的代理，目标全部失败。
		Proxy: nil,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return sm.dialTarget(hostInfo)
		},
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: httpResponseTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}
	defer transport.CloseIdleConnections()
	proxy.Transport = transport
	// WebSocket 等协议升级也走这里：ReverseProxy 把升级请求原样发给目标，握手成功后双向透传字节，
	// 子协议、扩展和帧类型都由两端自己协商。在服务器上终结 WebSocket 再经 ConnectWs 重新成帧
	// 会丢掉子协议，并把二进制帧改成文本帧。
	proxy.ServeHTTP(w, r)
}

// hostWithoutPort 取出 Host 头里的域名，去掉端口，并归一成映射表的键。
func hostWithoutPort(hostport string) string {
	if hostport == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return normalizeDomain(h)
	}
	return normalizeDomain(hostport)
}

// normalizeDomain 把域名归一成映射表的键：域名不区分大小写，末尾的根标签点可有可无。
func normalizeDomain(domain string) string {
	return strings.ToLower(strings.TrimSuffix(domain, "."))
}

// dialTarget 经网关连到映射的目标。IfHttps 时由网关对目标做 TLS，返回的连接上直接说明文 HTTP。
func (sm *SessionsManager) dialTarget(hostInfo *HttpProxy) (net.Conn, error) {
	if hostInfo.IfHttps {
		return sm.ConnectToTls(hostInfo.RunId, hostInfo.RemoteIP, hostInfo.RemotePort)
	}
	return sm.ConnectToTcp(hostInfo.RunId, hostInfo.RemoteIP, hostInfo.RemotePort)
}
