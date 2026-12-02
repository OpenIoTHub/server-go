package manager

import (
	"fmt"
	"github.com/OpenIoTHub/utils/models"
	"github.com/OpenIoTHub/utils/msg"
	"net"
)

// Connect to tcp
func (sm *SessionsManager) ConnectToTcp(runId, remoteIp string, remotePort int) (net.Conn, error) {
	stream, err := sm.GetStreamByID(runId)
	if err != nil {
		return nil, err
	}
	return writeAndReturn(stream, &models.ConnectTCP{
		TargetIP:   remoteIp,
		TargetPort: remotePort,
	})
}

func (sm *SessionsManager) ConnectToTls(runId, remoteIp string, remotePort int) (net.Conn, error) {
	stream, err := sm.GetStreamByID(runId)
	if err != nil {
		return nil, err
	}
	return writeAndReturn(stream, &models.ConnectSTCP{
		TargetIP:   remoteIp,
		TargetPort: remotePort,
	})
}

// Connect to udp
func (sm *SessionsManager) ConnectToUdp(runId, remoteIp string, remotePort int) (net.Conn, error) {
	stream, err := sm.GetStreamByID(runId)
	if err != nil {
		return nil, err
	}
	return writeAndReturn(stream, &models.ConnectUDP{
		TargetIP:   remoteIp,
		TargetPort: remotePort,
	})
}

// Connect to Serial Port
func (sm *SessionsManager) ConnectToSerialPort(runId string, msgsd *models.ConnectSerialPort) (net.Conn, error) {
	stream, err := sm.GetStreamByID(runId)
	if err != nil {
		return nil, err
	}
	return writeAndReturn(stream, msgsd)
}

func (sm *SessionsManager) ConnectToTapTun(runId string) (net.Conn, error) {
	stream, err := sm.GetStreamByID(runId)
	if err != nil {
		return nil, err
	}
	return writeAndReturn(stream, &models.NewService{Type: "tap"})
}

func (sm *SessionsManager) ConnectToSSH(runId, remoteIP string, remotePort int, userName, passWord string) (stream net.Conn, err error) {
	stream, err = sm.GetStreamByID(runId)
	if err != nil {
		return nil, err
	}
	return writeAndReturn(stream, &models.ConnectSSH{
		TargetIP:   remoteIP,
		TargetPort: remotePort,
		UserName:   userName,
		PassWord:   passWord,
	})
}

func (sm *SessionsManager) ConnectToWs(runId, targetUrl, protocol, origin string) (net.Conn, error) {
	stream, err := sm.GetStreamByID(runId)
	if err != nil {
		return nil, err
	}
	return writeAndReturn(stream, &models.ConnectWs{
		TargetUrl: targetUrl,
		Protocol:  protocol,
		Origin:    origin,
	})
}

func (sm *SessionsManager) ListenMulticastUDP(runId, ip string, port uint) (net.Conn, error) {
	stream, err := sm.GetStreamByID(runId)
	if err != nil {
		return nil, err
	}
	return writeAndReturn(stream, &models.NewService{
		Type:   "ListenMulticastUDP",
		Config: fmt.Sprintf("%s:%d", ip, port),
	})
}

func writeAndReturn(stream net.Conn, message interface{}) (net.Conn, error) {
	if err := msg.WriteMsg(stream, message); err != nil {
		_ = stream.Close()
		return nil, err
	}
	return stream, nil
}
