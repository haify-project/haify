package gateway

import (
	"context"
	"fmt"
	"time"

	"go.uber.org/zap"
)

// Reading and changing a running gateway's state, which lives on its state
// volume and so only on the node serving it (SMB users and shares, sync
// clients).

// gatewayServingNode returns the node serving resource's gateway, and every
// node that may serve it. what names the gateway and held what it keeps on its
// state volume, for the error when it is not running.
func (s *Manager) gatewayServingNode(ctx context.Context, resource, what, held string) (string, []string, error) {
	log := s.log()
	log.Debug("Manager.gatewayServingNode: start", zap.String("resource", resource))
	res, err := s.resources.GetResource(ctx, resource)
	if err != nil || res == nil {
		log.Debug("Manager.gatewayServingNode: resource lookup failed", zap.String("resource", resource), zap.Error(err))
		return "", nil, fmt.Errorf("look up %s: %v", resource, err)
	}
	hosts := gatewayNodes(res)
	states, err := s.gatewayTargetStates(ctx, hosts, resource)
	if err != nil {
		log.Debug("Manager.gatewayServingNode: target states unknown", zap.String("resource", resource), zap.Error(err))
		return "", nil, err
	}
	host, err := runningGatewayHost(hosts, states, resource)
	if err != nil {
		log.Debug("Manager.gatewayServingNode: serving node unclear", zap.String("resource", resource), zap.Error(err))
		return "", nil, err
	}
	if host == "" {
		log.Debug("Manager.gatewayServingNode: gateway not running", zap.String("resource", resource))
		return "", nil, fmt.Errorf("%s %s is not running; start it first: %s live on its state volume, which only the serving node has mounted", what, resource, held)
	}
	log.Debug("Manager.gatewayServingNode: found", zap.String("resource", resource), zap.String("host", host), zap.Strings("hosts", hosts))
	return host, hosts, nil
}

// readOn returns what cmd prints on host.
func (s *Manager) readOn(ctx context.Context, host, cmd string) (string, error) {
	log := s.log()
	reader, ok := s.deployment.(HostOutputReader)
	if !ok {
		log.Debug("Manager.readOn: deployment client cannot return output")
		return "", fmt.Errorf("deployment client cannot read node output")
	}
	start := time.Now()
	out, err := reader.ExecOutput(ctx, []string{host}, scriptCmd(cmd))
	if err != nil {
		log.Debug("Manager.readOn: exec failed", zap.String("host", host), zap.Duration("took", time.Since(start)), zap.Error(err))
		return "", err
	}
	text, ok := out[host]
	if !ok {
		log.Debug("Manager.readOn: host did not answer", zap.String("host", host), zap.Duration("took", time.Since(start)))
		return "", fmt.Errorf("%s did not answer", host)
	}
	log.Debug("Manager.readOn: read", zap.String("host", host), zap.Int("output_len", len(text)), zap.Duration("took", time.Since(start)))
	return text, nil
}
