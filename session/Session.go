package session

import (
	"crypto/subtle"
	"errors"
	"log"
	"net"
	"sync"
	"time"

	"github.com/OpenIoTHub/utils/models"
	"github.com/OpenIoTHub/utils/msg"
	"github.com/libp2p/go-yamux"
)

// workConnTimeout 是协议约定的工作连接等待时间（PROTOCOL §5.2）。
var workConnTimeout = 3 * time.Second

// 单个网关同时等待的工作连接数。超过后拒绝，避免一个会话拖住无限多条连接。
const maxPendingWorkConns = 64

// disableMuxerReadLimit 是 DisableMuxer 主连接上允许读到的字节数。
// 该连接上协议只允许服务器写 RequestNewWorkConn，网关不应发数据。
const disableMuxerReadLimit = 4096

type workWaiter struct {
	mu       sync.Mutex
	conn     net.Conn
	ready    chan struct{}
	canceled bool
}

// Session 是一个已登录网关。同一 RunId 再次登录会替换旧会话。
type Session struct {
	Id             string
	OS             string
	ARCH           string
	Version        string
	Token          string
	DisableMuxer   bool
	Conn           net.Conn
	GatewaySession *yamux.Session

	ctrlMu sync.Mutex

	mu      sync.Mutex
	alive   bool
	closed  chan struct{}
	waiters []*workWaiter
	once    sync.Once
}

// New 构造一个仍存活的网关会话。conn 与 mux 的所有权交给 Session，由 Shutdown 关闭。
func New(id, osName, arch, version, token string, disableMuxer bool, conn net.Conn, mux *yamux.Session) *Session {
	return &Session{
		Id:             id,
		OS:             osName,
		ARCH:           arch,
		Version:        version,
		Token:          token,
		DisableMuxer:   disableMuxer,
		Conn:           conn,
		GatewaySession: mux,
		alive:          true,
		closed:         make(chan struct{}),
	}
}

func (sess *Session) Alive() bool {
	sess.mu.Lock()
	alive := sess.alive
	sess.mu.Unlock()
	if !alive {
		return false
	}
	if sess.GatewaySession != nil && sess.GatewaySession.IsClosed() {
		return false
	}
	return true
}

// Shutdown 关闭主连接、yamux 会话和尚未取走的工作连接。可重复调用。
func (sess *Session) Shutdown() {
	sess.once.Do(func() {
		sess.markDead()
		if sess.GatewaySession != nil {
			_ = sess.GatewaySession.Close()
		}
		if sess.Conn != nil {
			_ = sess.Conn.Close()
		}
	})
}

func (sess *Session) markDead() {
	sess.mu.Lock()
	if !sess.alive {
		sess.mu.Unlock()
		return
	}
	sess.alive = false
	waiters := sess.waiters
	sess.waiters = nil
	close(sess.closed)
	sess.mu.Unlock()
	for _, w := range waiters {
		w.mu.Lock()
		w.canceled = true
		if w.conn != nil {
			_ = w.conn.Close()
			w.conn = nil
		}
		select {
		case <-w.ready:
		default:
			close(w.ready)
		}
		w.mu.Unlock()
	}
}

// DrainControl 读 DisableMuxer 的主连接直到对端关闭或发来数据。
// 网关不会在这条连接上发协议数据；读到数据视为异常并结束会话。
func (sess *Session) DrainControl() {
	if sess.Conn == nil {
		return
	}
	buf := make([]byte, 64)
	discarded := 0
	for {
		n, err := sess.Conn.Read(buf)
		if n > 0 {
			discarded += n
			if discarded > disableMuxerReadLimit {
				return
			}
		}
		if err != nil || n == 0 {
			return
		}
	}
}

func (sess *Session) GetStream() (net.Conn, error) {
	if sess.GatewaySession == nil || sess.DisableMuxer {
		return sess.GetNewWorkConn()
	}
	return sess.GatewaySession.OpenStream()
}

func (sess *Session) requestNewWorkConn() error {
	req := &models.RequestNewWorkConn{Type: "tcp", Config: ""}
	if sess.GatewaySession != nil && !sess.DisableMuxer {
		stream, err := sess.GatewaySession.OpenStream()
		if err != nil {
			return err
		}
		// 写完后有序关闭（FIN）。直接丢弃流会让 go-yamux 发出 RST，对端尚未读到的数据会被丢掉。
		writeErr := msg.WriteMsg(stream, req)
		closeErr := stream.Close()
		if writeErr != nil {
			return writeErr
		}
		return closeErr
	}
	if sess.DisableMuxer && sess.Conn != nil {
		sess.ctrlMu.Lock()
		defer sess.ctrlMu.Unlock()
		return msg.WriteMsg(sess.Conn, req)
	}
	return errors.New("RequestNewWorkConn err")
}

func (sess *Session) addWaiter() (*workWaiter, error) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if !sess.alive {
		return nil, errors.New("Session 处于断线状态")
	}
	if len(sess.waiters) >= maxPendingWorkConns {
		return nil, errors.New("工作连接请求过多")
	}
	w := &workWaiter{ready: make(chan struct{})}
	sess.waiters = append(sess.waiters, w)
	return w, nil
}

func (sess *Session) removeWaiterLocked(w *workWaiter) {
	for i, cur := range sess.waiters {
		if cur == w {
			sess.waiters = append(sess.waiters[:i], sess.waiters[i+1:]...)
			return
		}
	}
}

func (sess *Session) cancelWaiter(w *workWaiter) {
	sess.mu.Lock()
	sess.removeWaiterLocked(w)
	sess.mu.Unlock()

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.canceled {
		return
	}
	w.canceled = true
	if w.conn != nil {
		_ = w.conn.Close()
		w.conn = nil
	}
	select {
	case <-w.ready:
	default:
		close(w.ready)
	}
}

// DeliverWorkConn 把网关新建的工作连接交给正在等待的请求。
// 没有等待者、会话已关闭或该请求已取消时关闭连接并返回 false。
func (sess *Session) DeliverWorkConn(conn net.Conn) bool {
	if conn == nil {
		return false
	}
	sess.mu.Lock()
	if !sess.alive || len(sess.waiters) == 0 {
		sess.mu.Unlock()
		_ = conn.Close()
		return false
	}
	w := sess.waiters[0]
	sess.waiters = sess.waiters[1:]
	sess.mu.Unlock()

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.canceled {
		_ = conn.Close()
		return false
	}
	w.conn = conn
	close(w.ready)
	return true
}

// SecretMatches 判断工作连接携带的 Secret 是否就是这次登录用的 token。
func (sess *Session) SecretMatches(secret string) bool {
	if sess.Token == "" || len(secret) != len(sess.Token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(secret), []byte(sess.Token)) == 1
}

func (sess *Session) GetNewWorkConn() (net.Conn, error) {
	w, err := sess.addWaiter()
	if err != nil {
		return nil, err
	}
	if err = sess.requestNewWorkConn(); err != nil {
		log.Println(err.Error())
		sess.cancelWaiter(w)
		return nil, err
	}
	timer := time.NewTimer(workConnTimeout)
	defer timer.Stop()
	select {
	case <-w.ready:
		w.mu.Lock()
		conn := w.conn
		canceled := w.canceled
		w.conn = nil
		w.mu.Unlock()
		if canceled || conn == nil {
			if conn != nil {
				_ = conn.Close()
			}
			return nil, errors.New("Session 处于断线状态")
		}
		log.Println("获取工作连接成功！")
		return conn, nil
	case <-timer.C:
		sess.cancelWaiter(w)
		return nil, errors.New("获取WorkConn超时")
	case <-sess.closed:
		sess.cancelWaiter(w)
		return nil, errors.New("Session 处于断线状态")
	}
}

func (sess *Session) Task() {
	log.Printf("end session Task")
}
