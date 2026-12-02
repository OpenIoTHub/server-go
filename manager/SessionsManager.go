package manager

import (
	"errors"
	"log"
	"net"
	"sync"
	"time"

	pb "github.com/OpenIoTHub/openiothub_grpc_api/pb-go/proto/server"
	"github.com/OpenIoTHub/server-go/config"
	"github.com/OpenIoTHub/server-go/iface/runtimeStorage"
	"github.com/OpenIoTHub/server-go/imp/runtimeStorage/memImp"
	"github.com/OpenIoTHub/server-go/imp/runtimeStorage/redisImp"
	"github.com/OpenIoTHub/server-go/session"
	"github.com/gomodule/redigo/redis"
)

type SessionsManager struct {
	mu      sync.RWMutex
	Session map[string]*session.Session
	guard   connGuard
	//TODO 设置和使用，还有用于黑白名单使用的存储
	HttpProxyRuntimeStorage runtimeStorage.RuntimeStorageIfce
	pb.UnimplementedHttpManagerServer
}

var SessionsCtl SessionsManager

func InitSessionsCtl() {
	var httpProxyRuntimeStorage runtimeStorage.RuntimeStorageIfce
	if config.ConfigMode.RedisConfig.Enabled {
		httpProxyRuntimeStorage = redisImp.NewRuntimeStorageRedisImp(newRedisPool())
	} else {
		httpProxyRuntimeStorage = memImp.NewRuntimeStorageMemImp()
	}

	SessionsCtl = SessionsManager{
		Session:                 make(map[string]*session.Session),
		HttpProxyRuntimeStorage: httpProxyRuntimeStorage,
	}
}

func newRedisPool() *redis.Pool {
	return &redis.Pool{
		MaxIdle:         32,
		MaxActive:       256,
		IdleTimeout:     120 * time.Second,
		MaxConnLifetime: 30 * time.Minute,
		Dial: func() (redis.Conn, error) {
			redisConfigs := []redis.DialOption{
				redis.DialReadTimeout(time.Second),
				redis.DialWriteTimeout(time.Second),
				redis.DialConnectTimeout(time.Second),
				redis.DialDatabase(config.ConfigMode.RedisConfig.Database),
			}
			if config.ConfigMode.RedisConfig.NeedAuth {
				redisConfigs = append(redisConfigs, redis.DialPassword(config.ConfigMode.RedisConfig.Password))
			}
			return redis.Dial(
				config.ConfigMode.RedisConfig.Network,
				config.ConfigMode.RedisConfig.Address,
				redisConfigs...,
			)
		},
	}
}

func (sm *SessionsManager) lookupSession(id string) (*session.Session, error) {
	sm.mu.RLock()
	s := sm.Session[id]
	sm.mu.RUnlock()
	if s == nil {
		return nil, errors.New("Session id未注册")
	}
	return s, nil
}

func (sm *SessionsManager) GetSessionByID(id string) (*session.Session, error) {
	s, err := sm.lookupSession(id)
	if err != nil {
		return nil, err
	}
	if !s.Alive() {
		s.Shutdown()
		sm.removeIfSame(s)
		return nil, errors.New("Session 处于断线状态")
	}
	return s, nil
}

func (sm *SessionsManager) GetStreamByID(id string) (net.Conn, error) {
	mysession, err := sm.GetSessionByID(id)
	if err != nil {
		log.Println(err.Error())
		return nil, err
	}
	return mysession.GetStream()
}

func (sm *SessionsManager) GetNewWorkConnByID(id string) (net.Conn, error) {
	s, err := sm.GetSessionByID(id)
	if err != nil {
		log.Println(err.Error())
		return nil, err
	}
	return s.GetNewWorkConn()
}

func (sm *SessionsManager) SetSession(id string, s *session.Session) {
	sm.mu.Lock()
	old := sm.Session[id]
	sm.Session[id] = s
	sm.mu.Unlock()
	sm.watch(s)
	if old != nil && old != s {
		old.Shutdown()
	}
}

func (sm *SessionsManager) DelSession(id string) {
	sm.mu.Lock()
	s := sm.Session[id]
	delete(sm.Session, id)
	sm.mu.Unlock()
	if s != nil {
		s.Shutdown()
	}
}

func (sm *SessionsManager) removeIfSame(s *session.Session) {
	if s == nil {
		return
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if cur, ok := sm.Session[s.Id]; ok && cur == s {
		delete(sm.Session, s.Id)
	}
}

func (sm *SessionsManager) watch(s *session.Session) {
	go func() {
		if s.DisableMuxer {
			s.DrainControl()
		} else if s.GatewaySession != nil {
			<-s.GatewaySession.CloseChan()
		}
		s.Shutdown()
		sm.removeIfSame(s)
	}()
}
