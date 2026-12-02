package manager

import (
	"context"
	"errors"
	"fmt"
	"github.com/OpenIoTHub/server-go/config"
	"github.com/OpenIoTHub/utils/models"
	"github.com/OpenIoTHub/utils/msg"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"log"
	"time"
)

// 检查远端网关口的可用性，可用true
func (sm *SessionsManager) CheckRemoteStatus(targetType, runId, remoteIp string, remotePort int) (bool, error) {
	stream, err := sm.GetStreamByID(runId)
	if err != nil {
		log.Printf("get stream err: %v", err)
		return false, err
	}
	defer func() {
		if err := stream.Close(); err != nil {
			log.Println(err.Error())
		}
	}()
	_ = stream.SetDeadline(time.Now().Add(checkStatusTimeout))
	msgsd := &models.CheckStatusRequest{
		Type: targetType,
		Addr: fmt.Sprintf("%s:%d", remoteIp, remotePort),
	}
	err = msg.WriteMsg(stream, msgsd)
	if err != nil {
		log.Printf("%s", err.Error())
		return false, err
	}
	//:TODO 可能不会及时返还
	rawMsg, err := msg.ReadMsg(stream)
	if err != nil {
		return false, err
	}
	switch m := rawMsg.(type) {
	case *models.CheckStatusResponse:
		{
			if m.Code == 0 {
				return true, nil
			}
			return false, errors.New(m.Message)
		}
	default:
		break
	}
	return false, nil
}

func (sm *SessionsManager) UpdateAllHttpRemotePortStatus() {
	//TODO 只一个系统定时任务刷新所有http端口的状态
	HttpProxyMap := sm.GetAllHttpProxy()
	for _, hp := range HttpProxyMap {
		hp.UpdateRemotePortStatus()
		//更新配置
		sm.AddOrUpdateHttpProxy(hp)
	}
}

func checkOpenIoTHubToken(key, tokenStr, id string) (token *models.TokenClaims, err error) {
	token, err = decodeSignedToken(key, tokenStr)
	if err != nil {
		log.Println(err.Error())
		return nil, err
	}
	if !token.IfContainPermission(models.PermissionOpenIoTHubLogin) {
		log.Printf("token type err ,%+v not 2(OpenIoTHub)", token.Permission)
		return nil, errors.New("not gateway token")
	}
	if id != "" && token.RunId != id {
		log.Printf("RunId: %s not %s", token.RunId, id)
		return nil, errors.New("id check error")
	}
	return
}

func authOpenIoTHubGrpc(ctx context.Context, id string) (*models.TokenClaims, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return nil, status.Errorf(codes.Unauthenticated, "metadata.FromIncomingContext err")
	}
	jwts, ok := md["jwt"]
	if !ok || len(jwts) == 0 || jwts[0] == "" {
		return nil, status.Errorf(codes.Unauthenticated, "jwt is empty")
	}
	token, err := checkOpenIoTHubToken(config.ConfigMode.Security.LoginKey, jwts[0], id)
	if err != nil {
		return nil, status.Errorf(codes.Unauthenticated, "%s", err.Error())
	}
	return token, nil
}
