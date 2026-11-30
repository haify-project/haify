package mcpserver

import (
	"context"
	"fmt"

	haifypb "github.com/haify-project/haify/api/proto/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/zap"
)

type syncGatewayCreateIn struct {
	Resource  string `json:"resource" jsonschema:"existing DRBD resource whose volume is the synced directory"`
	ServiceIP string `json:"service_ip" jsonschema:"floating service IP in CIDR notation, e.g. 192.168.1.220/24"`
	Port      int32  `json:"port,omitempty" jsonschema:"HTTPS port; default 3378"`
}

type syncClientsOut struct {
	URL         string   `json:"url"`
	Fingerprint string   `json:"fingerprint"`
	Clients     []string `json:"clients"`
}

// registerSync adds the sync gateway tools. Adding a machine is left to the
// CLI and the web UI on purpose: its token, shown once, would otherwise be
// stored in the model conversation's transcript.
func (s *Server) registerSync(srv *mcp.Server) {
	addWrite(s, srv, writeTool("haify_gateway_create_sync", "Create sync gateway",
		"Serve a DRBD resource's volume as a directory that macOS, Windows and Linux machines keep a full local "+
			"copy of with haify-sync, working offline and syncing when connected; fails over with the resource. "+
			"Machines are added afterwards with `haify gateway sync client add`, which prints the join command."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in syncGatewayCreateIn) (*mcp.CallToolResult, opResult, error) {
			s.logger.Debug("haify_gateway_create_sync: creating sync gateway", zap.String("resource", in.Resource),
				zap.String("service_ip", in.ServiceIP), zap.Int32("port", in.Port))
			resp, err := s.client.CreateSyncGateway(ctx, &haifypb.CreateSyncGatewayRequest{
				Resource: in.Resource, ServiceIp: in.ServiceIP, Port: in.Port,
			})
			if err != nil {
				s.logger.Debug("haify_gateway_create_sync: create failed", zap.String("resource", in.Resource), zap.Error(err))
				return nil, opResult{}, err
			}
			if !resp.Success {
				s.logger.Debug("haify_gateway_create_sync: controller reported failure", zap.String("message", resp.Message))
				return nil, opResult{}, fmt.Errorf("create sync gateway: %s", resp.Message)
			}
			s.logger.Debug("haify_gateway_create_sync: created", zap.String("resource", in.Resource), zap.String("url", resp.Url))
			return nil, ok(fmt.Sprintf("%s; certificate %s", resp.Message, resp.Fingerprint)), nil
		})

	addRead(s, srv, readOnlyTool("haify_gateway_sync_clients", "List sync gateway clients",
		"The URL, certificate fingerprint and allowed machines of a running sync gateway."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in gatewayResourceIn) (*mcp.CallToolResult, syncClientsOut, error) {
			s.logger.Debug("haify_gateway_sync_clients: listing", zap.String("resource", in.Resource))
			resp, err := s.client.ListSyncClients(ctx, in.Resource)
			if err != nil {
				s.logger.Debug("haify_gateway_sync_clients: list failed", zap.String("resource", in.Resource), zap.Error(err))
				return nil, syncClientsOut{}, err
			}
			s.logger.Debug("haify_gateway_sync_clients: listed", zap.String("resource", in.Resource), zap.Int("count", len(resp.Clients)))
			return nil, syncClientsOut{URL: resp.Url, Fingerprint: resp.Fingerprint, Clients: resp.Clients}, nil
		})
}
