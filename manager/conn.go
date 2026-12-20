package manager

import (
	"errors"
	stdio "io"
	"log"
	"net"
	"time"

	"github.com/OpenIoTHub/server-go/config"
	"github.com/OpenIoTHub/server-go/session"
	utilsio "github.com/OpenIoTHub/utils/io"
	"github.com/OpenIoTHub/utils/models"
	"github.com/OpenIoTHub/utils/msg"
	"github.com/libp2p/go-yamux"
)

func (sm *SessionsManager) connHdl(conn net.Conn) {
	kept := false
	defer func() {
		if r := recover(); r != nil {
			log.Printf("connHdl panic: %v", r)
		}
		if !kept && conn != nil {
			_ = conn.Close()
		}
	}()
	conn = sm.guard.track(conn)
	if conn == nil {
		// track 已经关闭超限连接。
		kept = true
		return
	}

	peer := remoteIP(conn.RemoteAddr())
	_ = conn.SetReadDeadline(time.Now().Add(firstMessageTimeout))
	rawMsg, err := msg.ReadMsg(&stdio.LimitedReader{R: conn, N: firstMessageMaxBytes})
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		if !quietReadErr(err) {
			log.Printf("%s: 读取首条消息失败: %v", peer, err)
		}
		return
	}

	switch m := rawMsg.(type) {
	case *models.GatewayLogin:
		kept = sm.gatewayLogin(conn, m, peer)
	case *models.GatewayWorkConn:
		kept = sm.gatewayWorkConn(conn, m, peer)
	case *models.OpenIoTHubLogin:
		kept = sm.startOpenIoTHubLogin(conn, m, peer)
	case *models.GetMyUDPPublicAddr:
		// 反射观测到的公网 TCP 源地址，供 TCP 打洞获取外网映射端口。
		if tcpAddr, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			_ = msg.WriteMsg(conn, &net.UDPAddr{IP: tcpAddr.IP, Port: tcpAddr.Port})
		}
	default:
		log.Printf("%s: 首条消息不是登录类消息", peer)
	}
}

func (sm *SessionsManager) gatewayLogin(conn net.Conn, m *models.GatewayLogin, peer string) bool {
	claims, err := decodeGatewayToken(m.Token)
	if err != nil || claims == nil {
		log.Printf("%s: 网关 token 无法接受: %v", peer, err)
		return false
	}
	if !validRunID(claims.RunId) {
		log.Printf("%s: 网关 token 的 RunId 无效", peer)
		return false
	}
	log.Printf("新Gateway登录： runId：%s 系统：%s 架构：%s Version：%s 禁止muxer：%t from %s",
		claims.RunId, clipMeta(m.Os), clipMeta(m.Arch), clipMeta(m.Version), m.DisableMuxer, peer)

	var mux *yamux.Session
	if !m.DisableMuxer {
		mux, err = yamux.Client(conn, yamux.DefaultConfig())
		if err != nil {
			log.Printf("%s: 建立 yamux 失败: %v", peer, err)
			return false
		}
	}
	sm.SetSession(claims.RunId, session.New(
		claims.RunId,
		clipMeta(m.Os),
		clipMeta(m.Arch),
		clipMeta(m.Version),
		m.Token,
		m.DisableMuxer,
		conn,
		mux,
	))
	return true
}

func (sm *SessionsManager) gatewayWorkConn(conn net.Conn, m *models.GatewayWorkConn, peer string) bool {
	if !validRunID(m.RunId) {
		log.Printf("%s: 工作连接 RunId 无效", peer)
		return false
	}
	gateway, err := sm.GetSessionByID(m.RunId)
	if err != nil {
		log.Printf("%s: 工作连接对应的网关 %s 不可用: %v", peer, m.RunId, err)
		return false
	}
	if !gateway.SecretMatches(m.Secret) {
		log.Printf("%s: 工作连接的 Secret 与网关 %s 的登录 token 不符", peer, m.RunId)
		return false
	}
	log.Printf("GatewayWorkConn: %s @ %s from %s", m.RunId, clipMeta(m.Version), peer)
	if !gateway.DeliverWorkConn(conn) {
		log.Printf("网关 %s 没有正在等待的工作连接，已关闭", m.RunId)
		return false
	}
	return true
}

func (sm *SessionsManager) startOpenIoTHubLogin(conn net.Conn, m *models.OpenIoTHubLogin, peer string) bool {
	claims, err := decodeSignedToken(config.ConfigMode.Security.LoginKey, m.Token)
	if err != nil {
		log.Printf("%s: 访问端 token 校验失败: %v", peer, err)
		return false
	}
	if claims == nil || !claims.IfContainPermission(models.PermissionOpenIoTHubLogin) {
		log.Printf("%s: token type err ,not PermissionOpenIoTHubLogin", peer)
		return false
	}
	if !validRunID(claims.RunId) {
		log.Printf("%s: 访问端 token 的 RunId 无效", peer)
		return false
	}
	log.Printf("新OpenIoTHub登录： runId：%s 系统：%s 架构：%s Version：%s from %s",
		claims.RunId, clipMeta(m.Os), clipMeta(m.Arch), clipMeta(m.Version), peer)
	go sm.openIoTHubLoginHdl(claims.RunId, conn)
	return true
}

func quietReadErr(err error) bool {
	if errors.Is(err, stdio.EOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func writeCheck(conn net.Conn, code int, message string) error {
	return msg.WriteMsg(conn, &models.CheckStatusResponse{Code: code, Message: message})
}

// openIoTHubLoginHdl 处理访问端登录。失败时回 Code=1 并关闭连接；成功时桥接。
func (sm *SessionsManager) openIoTHubLoginHdl(id string, conn net.Conn) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("openIoTHubLoginHdl panic: %v", r)
		}
		_ = conn.Close()
	}()

	gateway, err := sm.GetSessionByID(id)
	if err != nil {
		_ = writeCheck(conn, 1, err.Error())
		time.Sleep(100 * time.Millisecond)
		return
	}
	if gateway.DisableMuxer {
		sm.serveWithoutMux(id, conn)
		return
	}
	workConn, err := sm.GetNewWorkConnByID(id)
	if err != nil {
		log.Println(err.Error())
		_ = writeCheck(conn, 1, err.Error())
		time.Sleep(100 * time.Millisecond)
		return
	}
	if err = writeCheck(conn, 0, ""); err != nil {
		_ = workConn.Close()
		return
	}
	time.Sleep(100 * time.Millisecond)
	utilsio.Join(workConn, conn)
}

// serveWithoutMux 实现 PROTOCOL §5.4：登录应答后先消费访问端的 NewSubSession，
// 再对访问端做 yamux Server，每条流配一条工作连接。
func (sm *SessionsManager) serveWithoutMux(id string, conn net.Conn) {
	if err := writeCheck(conn, 0, ""); err != nil {
		return
	}
	time.Sleep(100 * time.Millisecond)
	_ = conn.SetReadDeadline(time.Now().Add(newSubSessionTimeout))
	raw, err := msg.ReadMsg(conn)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		log.Printf("DisableMuxer: 读取 NewSubSession 失败: %v", err)
		return
	}
	if _, ok := raw.(*models.NewSubSession); !ok {
		log.Printf("DisableMuxer: 访问端发来意外的消息")
		return
	}
	mux, err := yamux.Server(conn, yamux.DefaultConfig())
	if err != nil {
		log.Println(err.Error())
		return
	}
	defer mux.Close()
	for {
		mobile, err := mux.Accept()
		if err != nil {
			log.Println(err)
			return
		}
		go bridgeWithoutMux(sm, id, mobile)
	}
}

func bridgeWithoutMux(sm *SessionsManager, id string, mobile net.Conn) {
	work, err := sm.GetStreamByID(id)
	if err != nil {
		log.Println(err.Error())
		_ = mobile.Close()
		return
	}
	utilsio.Join(work, mobile)
}
