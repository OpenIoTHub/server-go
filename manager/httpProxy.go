package manager

import (
	"fmt"
	"github.com/OpenIoTHub/utils/io"
	"golang.org/x/net/websocket"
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

	scheme := "http"
	if hostInfo.IfHttps {
		scheme = "https"
	}
	remote, err := url.Parse(fmt.Sprintf("%s://%s/", scheme, r.Host))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if isWebsocket(r.Header) {
		websocket.Handler(func(ws *websocket.Conn) {
			pro := "ws"
			orgpro := "http"
			if hostInfo.IfHttps {
				pro = "wss"
				orgpro = "https"
			}
			conn, err := sm.ConnectToWs(hostInfo.RunId, fmt.Sprintf("%s://%s:%d%s", pro, hostInfo.RemoteIP, hostInfo.RemotePort, r.URL.RequestURI()),
				"", fmt.Sprintf("%s://%s:%d%s", orgpro, hostInfo.RemoteIP, hostInfo.RemotePort, r.URL.RequestURI()))
			if err != nil {
				log.Printf("websocket: %v", err)
				return
			}
			defer conn.Close()
			io.Join(ws, conn)
		}).ServeHTTP(w, r)
		return
	}
	proxy := httputil.NewSingleHostReverseProxy(remote)
	transport := &http.Transport{
		// 隧道必须直达网关。读取 HTTP_PROXY 会把请求送去环境里的代理，目标全部失败。
		Proxy:                 nil,
		Dial:                  sm.dial,
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: httpResponseTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}
	defer transport.CloseIdleConnections()
	proxy.Transport = transport
	proxy.ServeHTTP(w, r)
}

func hostWithoutPort(hostport string) string {
	if hostport == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

func isWebsocket(h http.Header) bool {
	for _, v := range h.Values("Upgrade") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "websocket") {
				return true
			}
		}
	}
	return false
}

func (sm *SessionsManager) dial(network, address string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	hostInfo, err := sm.GetOneHttpProxy(host)
	if err != nil {
		return nil, err
	}
	if hostInfo.IfHttps {
		return sm.ConnectToTls(hostInfo.RunId, hostInfo.RemoteIP, hostInfo.RemotePort)
	}
	return sm.ConnectToTcp(hostInfo.RunId, hostInfo.RemoteIP, hostInfo.RemotePort)
}
