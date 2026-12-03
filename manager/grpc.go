package manager

import (
	"context"
	"fmt"
	pb "github.com/OpenIoTHub/openiothub_grpc_api/pb-go/proto/server"
	"github.com/OpenIoTHub/server-go/config"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"log"
	"net"
)

// grpc
func (sm *SessionsManager) StartgRpcListenAndServ() {
	go func() {
		//TODO 如果是IP则使用不安全的连接，如果是域名则使用安全的连接
		opts := []grpc.ServerOption{
			grpc.MaxConcurrentStreams(256),
			grpc.ConnectionTimeout(tlsHandshakeTimeout),
		}
		if net.ParseIP(config.ConfigMode.PublicIp) == nil {
			opts = append(opts, grpc.Creds(credentials.NewTLS(autocertManager.TLSConfig())))
		}
		s := grpc.NewServer(opts...)
		pb.RegisterHttpManagerServer(s, sm)
		lis, err := net.Listen("tcp", fmt.Sprintf(":%d", config.ConfigMode.Common.GrpcPort))
		if err != nil {
			log.Printf("grpc listen: %v", err)
			return
		}
		reflection.Register(s)
		if err := s.Serve(sm.guard.wrapListener(lis)); err != nil {
			log.Printf("grpc serve: %v", err)
		}
	}()
}

func validateHTTPConfig(in *pb.HTTPConfig) error {
	if in == nil || !validDomain(in.Domain) || !validRemoteIP(in.RemoteIP) {
		return status.Error(codes.InvalidArgument, "invalid http proxy config")
	}
	if in.RemotePort <= 0 || in.RemotePort > 65535 {
		return status.Error(codes.InvalidArgument, "invalid remote port")
	}
	if !validCredential(in.UserName) || !validCredential(in.Password) || len(in.Description) > maxDescriptionLen {
		return status.Error(codes.InvalidArgument, "invalid http proxy config")
	}
	return nil
}

// ownedByAnother 判断 domain 是否已经映射给了别的 RunId。
func (sm *SessionsManager) ownedByAnother(domain, runId string) bool {
	if domain == "" {
		return false
	}
	existing, err := sm.GetOneHttpProxy(domain)
	return err == nil && existing.RunId != "" && existing.RunId != runId
}

func httpProxyFromConfig(in *pb.HTTPConfig) *HttpProxy {
	return &HttpProxy{
		Domain:      in.Domain,
		RunId:       in.RunId,
		RemoteIP:    in.RemoteIP,
		RemotePort:  int(in.RemotePort),
		UserName:    in.UserName,
		Password:    in.Password,
		IfHttps:     in.IfHttps,
		Description: in.Description,
	}
}

func (sm *SessionsManager) CreateOneHTTP(ctx context.Context, in *pb.HTTPConfig) (*pb.HTTPConfig, error) {
	claims, err := authOpenIoTHubGrpc(ctx, in.GetRunId())
	if err != nil {
		return in, err
	}
	if err = validateHTTPConfig(in); err != nil {
		return in, err
	}
	in.RunId = claims.RunId
	log.Println("CreateOneHTTP:", in.Domain)
	// 创建会覆盖同名映射，所以和更新、删除一样要查归属，否则任何合法 token 都能把别人的域名指到自己的网关。
	if sm.ownedByAnother(in.Domain, claims.RunId) {
		return in, status.Error(codes.PermissionDenied, "domain not owned by this run id")
	}
	return in, sm.AddOrUpdateHttpProxy(httpProxyFromConfig(in))
}

func (sm *SessionsManager) UpdateOneHTTP(ctx context.Context, in *pb.HTTPConfig) (*pb.HTTPConfig, error) {
	claims, err := authOpenIoTHubGrpc(ctx, in.GetRunId())
	if err != nil {
		return in, err
	}
	if err = validateHTTPConfig(in); err != nil {
		return in, err
	}
	in.RunId = claims.RunId
	log.Println("UpdateOneHTTP:", in.Domain)
	if sm.ownedByAnother(in.Domain, claims.RunId) {
		return in, status.Error(codes.PermissionDenied, "domain not owned by this run id")
	}
	sm.DelHttpProxy(in.Domain)
	return in, sm.AddOrUpdateHttpProxy(httpProxyFromConfig(in))
}

func (sm *SessionsManager) DeleteOneHTTP(ctx context.Context, in *pb.HTTPConfig) (*emptypb.Empty, error) {
	claims, err := authOpenIoTHubGrpc(ctx, in.GetRunId())
	if err != nil {
		return &emptypb.Empty{}, err
	}
	log.Println("DeleteOneHTTP:", in.Domain)
	if sm.ownedByAnother(in.Domain, claims.RunId) {
		return &emptypb.Empty{}, status.Error(codes.PermissionDenied, "domain not owned by this run id")
	}
	sm.DelHttpProxy(in.Domain)
	return &emptypb.Empty{}, nil
}

func (sm *SessionsManager) GetOneHTTP(ctx context.Context, in *pb.HTTPConfig) (*pb.HTTPConfig, error) {
	claims, err := authOpenIoTHubGrpc(ctx, in.GetRunId())
	if err != nil {
		return in, err
	}
	config, err := sm.GetOneHttpProxy(in.Domain)
	if err != nil {
		return &pb.HTTPConfig{}, err
	}
	if config.RunId != claims.RunId {
		return &pb.HTTPConfig{}, status.Error(codes.PermissionDenied, "domain not owned by this run id")
	}
	return &pb.HTTPConfig{
		Domain:           config.Domain,
		RunId:            config.RunId,
		RemoteIP:         config.RemoteIP,
		RemotePort:       int32(config.RemotePort),
		UserName:         config.UserName,
		Password:         config.Password,
		IfHttps:          config.IfHttps,
		Description:      config.Description,
		RemotePortStatus: config.RemotePortStatus,
	}, nil
}

func (sm *SessionsManager) GetAllHTTP(ctx context.Context, in *pb.Device) (*pb.HTTPList, error) {
	var cfgs []*pb.HTTPConfig
	claims, err := authOpenIoTHubGrpc(ctx, in.RunId)
	if err != nil {
		return &pb.HTTPList{HTTPConfigs: cfgs}, err
	}
	for _, config := range sm.GetAllHttpProxy() {
		if config.RunId == claims.RunId && config.RemoteIP == in.Addr {
			cfgs = append(cfgs, &pb.HTTPConfig{
				Domain:           config.Domain,
				RunId:            config.RunId,
				RemoteIP:         config.RemoteIP,
				RemotePort:       int32(config.RemotePort),
				UserName:         config.UserName,
				Password:         config.Password,
				IfHttps:          config.IfHttps,
				Description:      config.Description,
				RemotePortStatus: config.RemotePortStatus,
			})
		}
	}
	return &pb.HTTPList{HTTPConfigs: cfgs}, nil
}

//grpc end
