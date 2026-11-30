package controller

import (
	"context"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	haifypb "github.com/haify-project/haify/api/proto/v1"
	"github.com/haify-project/haify/pkg/database"
	"github.com/haify-project/haify/pkg/gateway"
)

// Sync gateway handlers. The gateway is in pkg/gateway/sync.go, the protocol
// and the client in pkg/dirsync; stop, start and delete are the common gateway
// RPCs. Client tokens are never traced, only whether one was made.

func (s *Server) CreateSyncGateway(ctx context.Context, req *haifypb.CreateSyncGatewayRequest) (*haifypb.CreateSyncGatewayResponse, error) {
	log := s.serverLog()
	log.Debug("CreateSyncGateway: creating", zap.String("resource", req.Resource), zap.String("service_ip", req.ServiceIp),
		zap.Int32("port", req.Port))
	if err := s.ctrl.assertPromoterAllowed(ctx, req.Resource, "a sync gateway"); err != nil {
		log.Debug("CreateSyncGateway: promoter not allowed on resource", zap.String("resource", req.Resource), zap.Error(err))
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	start := time.Now()
	resp, err := gateway.NewSyncManager(s.gateway).CreateSyncGateway(ctx, req)
	if err != nil {
		log.Debug("CreateSyncGateway: gateway manager failed", zap.String("resource", req.Resource),
			zap.Duration("took", time.Since(start)), zap.Error(err))
		return resp, err
	}
	log.Debug("CreateSyncGateway: gateway created on nodes", zap.String("resource", req.Resource), zap.Duration("took", time.Since(start)))
	if s.ctrl.db == nil {
		log.Debug("CreateSyncGateway: no database, record not saved", zap.String("resource", req.Resource))
		return resp, nil
	}
	gw := &database.Gateway{
		Name:     req.Resource + "-sync",
		Resource: req.Resource,
		Type:     database.GatewayTypeSync,
		Config: map[string]interface{}{
			"service_ip":   req.ServiceIp,
			"service_host": gatewayServiceHost(req.ServiceIp),
			"url":          resp.Url,
			"fingerprint":  resp.Fingerprint,
		},
		Status: "configured",
	}
	if err := s.ctrl.db.SaveGateway(ctx, gw); err != nil {
		s.ctrl.logger.Error("Failed to save gateway to database", zap.Error(err))
	} else {
		log.Debug("CreateSyncGateway: saved gateway record", zap.String("gateway", gw.Name))
	}
	return resp, nil
}

func (s *Server) AddSyncClient(ctx context.Context, req *haifypb.AddSyncClientRequest) (*haifypb.AddSyncClientResponse, error) {
	log := s.serverLog()
	log.Debug("AddSyncClient: adding", zap.String("resource", req.Resource), zap.String("client", req.Name))
	token, info, err := gateway.NewSyncManager(s.gateway).AddSyncClient(ctx, req.Resource, req.Name)
	if err != nil {
		log.Debug("AddSyncClient: failed", zap.String("resource", req.Resource), zap.String("client", req.Name), zap.Error(err))
		return &haifypb.AddSyncClientResponse{Success: false, Message: err.Error()}, nil
	}
	log.Debug("AddSyncClient: added", zap.String("resource", req.Resource), zap.String("client", req.Name),
		zap.Bool("has_token", token != ""))
	return &haifypb.AddSyncClientResponse{Success: true, Message: "sync client " + req.Name + " added",
		Token: token, Url: info.URL, Fingerprint: info.Fingerprint}, nil
}

func (s *Server) RemoveSyncClient(ctx context.Context, req *haifypb.RemoveSyncClientRequest) (*haifypb.RemoveSyncClientResponse, error) {
	log := s.serverLog()
	log.Debug("RemoveSyncClient: removing", zap.String("resource", req.Resource), zap.String("client", req.Name))
	if err := gateway.NewSyncManager(s.gateway).RemoveSyncClient(ctx, req.Resource, req.Name); err != nil {
		log.Debug("RemoveSyncClient: failed", zap.String("resource", req.Resource), zap.String("client", req.Name), zap.Error(err))
		return &haifypb.RemoveSyncClientResponse{Success: false, Message: err.Error()}, nil
	}
	return &haifypb.RemoveSyncClientResponse{Success: true,
		Message: "sync client " + req.Name + " removed; its local copy stays as it is, no longer synced"}, nil
}

func (s *Server) ListSyncClients(ctx context.Context, req *haifypb.ListSyncClientsRequest) (*haifypb.ListSyncClientsResponse, error) {
	log := s.serverLog()
	log.Debug("ListSyncClients: listing", zap.String("resource", req.Resource))
	info, err := gateway.NewSyncManager(s.gateway).SyncGatewayInfo(ctx, req.Resource)
	if err != nil {
		log.Debug("ListSyncClients: failed", zap.String("resource", req.Resource), zap.Error(err))
		return &haifypb.ListSyncClientsResponse{Success: false, Message: err.Error()}, nil
	}
	log.Debug("ListSyncClients: listed", zap.String("resource", req.Resource), zap.Int("count", len(info.Clients)))
	return &haifypb.ListSyncClientsResponse{Success: true, Clients: info.Clients, Url: info.URL, Fingerprint: info.Fingerprint}, nil
}
