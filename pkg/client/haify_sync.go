package client

import (
	"context"
	"fmt"

	haifypb "github.com/haify-project/haify/api/proto/v1"
	"go.uber.org/zap"
)

// CreateSyncGateway creates a sync gateway.
func (c *HaifyClient) CreateSyncGateway(ctx context.Context, req *haifypb.CreateSyncGatewayRequest) (*haifypb.CreateSyncGatewayResponse, error) {
	zap.L().Debug("HaifyClient.CreateSyncGateway: sending request", zap.String("resource", req.GetResource()),
		zap.String("service_ip", req.GetServiceIp()), zap.Int32("port", req.GetPort()))
	return c.client.CreateSyncGateway(ctx, req)
}

// AddSyncClient creates a machine's token on a running sync gateway.
func (c *HaifyClient) AddSyncClient(ctx context.Context, resource, name string) (*haifypb.AddSyncClientResponse, error) {
	log := zap.L()
	log.Debug("HaifyClient.AddSyncClient: sending request", zap.String("resource", resource), zap.String("client", name))
	resp, err := c.client.AddSyncClient(ctx, &haifypb.AddSyncClientRequest{Resource: resource, Name: name})
	if err != nil {
		log.Debug("HaifyClient.AddSyncClient: call failed", zap.Error(err))
		return nil, err
	}
	if !resp.Success {
		return nil, fmt.Errorf("%s", resp.Message)
	}
	log.Debug("HaifyClient.AddSyncClient: done", zap.Bool("has_token", resp.Token != ""))
	return resp, nil
}

// RemoveSyncClient revokes a machine's token.
func (c *HaifyClient) RemoveSyncClient(ctx context.Context, resource, name string) error {
	zap.L().Debug("HaifyClient.RemoveSyncClient: sending request", zap.String("resource", resource), zap.String("client", name))
	resp, err := c.client.RemoveSyncClient(ctx, &haifypb.RemoveSyncClientRequest{Resource: resource, Name: name})
	return smbResult(resp, err)
}

// ListSyncClients lists a sync gateway's machines, with its address and
// certificate fingerprint.
func (c *HaifyClient) ListSyncClients(ctx context.Context, resource string) (*haifypb.ListSyncClientsResponse, error) {
	log := zap.L()
	log.Debug("HaifyClient.ListSyncClients: sending request", zap.String("resource", resource))
	resp, err := c.client.ListSyncClients(ctx, &haifypb.ListSyncClientsRequest{Resource: resource})
	if err != nil {
		log.Debug("HaifyClient.ListSyncClients: call failed", zap.Error(err))
		return nil, err
	}
	if !resp.Success {
		return nil, fmt.Errorf("%s", resp.Message)
	}
	log.Debug("HaifyClient.ListSyncClients: done", zap.Int("count", len(resp.Clients)))
	return resp, nil
}
