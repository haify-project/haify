package gateway

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/haify-project/haify/pkg/dirsync"
	"go.uber.org/zap"
)

// Clients of a running sync gateway: one token per machine. The token is made
// here and returned once; the gateway keeps only its hash, on the state
// volume, and the server rereads the file on change, so adding or removing a
// machine needs no restart. Traces say whether a token exists, never what it is.

var syncClientRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

func validateSyncClient(name string) error {
	if !syncClientRE.MatchString(name) {
		return fmt.Errorf("client name %q: use letters, digits, '.', '_' and '-' (at most 63)", name)
	}
	return nil
}

// SyncInfo is what a client needs to join a gateway.
type SyncInfo struct {
	URL         string
	Fingerprint string
	Clients     []string
}

func (s *SyncManager) servingNode(ctx context.Context, resource string) (string, error) {
	host, _, err := s.gatewayServingNode(ctx, resource, "sync gateway", "its clients")
	return host, err
}

// SyncGatewayInfo reads the gateway's address, certificate fingerprint and
// clients from the node serving it.
func (s *SyncManager) SyncGatewayInfo(ctx context.Context, resource string) (*SyncInfo, error) {
	log := s.log()
	log.Debug("SyncManager.SyncGatewayInfo: start", zap.String("resource", resource))
	host, err := s.servingNode(ctx, resource)
	if err != nil {
		return nil, err
	}
	script := fmt.Sprintf(`set -e
cat %[1]s
%[2]s cert --state %[3]s
echo '--clients--'
cut -d: -f1 %[4]s
`, syncEnvPath(resource), syncBinary, syncDir(resource), syncTokensPath(resource))
	out, err := s.readOn(ctx, host, script)
	if err != nil {
		log.Debug("SyncManager.SyncGatewayInfo: reading failed", zap.String("host", host), zap.Error(err))
		return nil, err
	}
	info := parseSyncInfo(out)
	log.Debug("SyncManager.SyncGatewayInfo: read", zap.String("host", host), zap.String("url", info.URL),
		zap.Int("clients", len(info.Clients)))
	return info, nil
}

// parseSyncInfo reads the output of SyncGatewayInfo's script.
func parseSyncInfo(out string) *SyncInfo {
	info := &SyncInfo{Fingerprint: fingerprintRE.FindString(out)}
	head, clients, _ := strings.Cut(out, "--clients--")
	for _, line := range strings.Split(head, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "HAIFY_SYNC_LISTEN="); ok {
			v = strings.Trim(v, `'"`)
			if i := strings.LastIndex(v, ":"); i > 0 {
				port, _ := strconv.Atoi(v[i+1:])
				info.URL = syncURL(strings.Trim(v[:i], "[]"), port)
			}
		}
	}
	for _, line := range strings.Split(clients, "\n") {
		if n := strings.TrimSpace(line); n != "" && !strings.HasPrefix(n, "#") {
			info.Clients = append(info.Clients, n)
		}
	}
	sort.Strings(info.Clients)
	return info
}

// AddSyncClient creates a token for a machine, replacing any it had, and
// returns the token with what the machine needs to join.
func (s *SyncManager) AddSyncClient(ctx context.Context, resource, name string) (string, *SyncInfo, error) {
	log := s.log()
	log.Debug("SyncManager.AddSyncClient: start", zap.String("resource", resource), zap.String("client", name))
	if err := validateSyncClient(name); err != nil {
		return "", nil, invalidArgument(err)
	}
	host, err := s.servingNode(ctx, resource)
	if err != nil {
		return "", nil, err
	}
	token, err := dirsync.NewToken()
	if err != nil {
		return "", nil, err
	}
	f := syncTokensPath(resource)
	script := fmt.Sprintf(`set -e
{ grep -v '^%[1]s:' %[2]s || true; echo '%[1]s:%[3]s'; } > %[2]s.new
chmod 600 %[2]s.new && mv %[2]s.new %[2]s
`, name, f, dirsync.HashToken(token))
	if err := s.runScript(ctx, []string{host}, script); err != nil {
		log.Debug("SyncManager.AddSyncClient: writing token failed", zap.String("host", host), zap.Error(err))
		return "", nil, fmt.Errorf("record the client on %s: %w", host, err)
	}
	s.logger.Info("Added sync client", zap.String("resource", resource), zap.String("client", name))
	info, err := s.SyncGatewayInfo(ctx, resource)
	if err != nil {
		return "", nil, err
	}
	log.Debug("SyncManager.AddSyncClient: done", zap.String("client", name), zap.Bool("has_token", token != ""))
	return token, info, nil
}

// RemoveSyncClient revokes a machine's token. Its local copy stays as it is,
// no longer synced.
func (s *SyncManager) RemoveSyncClient(ctx context.Context, resource, name string) error {
	log := s.log()
	log.Debug("SyncManager.RemoveSyncClient: start", zap.String("resource", resource), zap.String("client", name))
	if err := validateSyncClient(name); err != nil {
		return invalidArgument(err)
	}
	host, err := s.servingNode(ctx, resource)
	if err != nil {
		return err
	}
	f := syncTokensPath(resource)
	script := fmt.Sprintf(`set -e
grep -q '^%[1]s:' %[2]s || { echo "no sync client %[1]s" >&2; exit 1; }
grep -v '^%[1]s:' %[2]s > %[2]s.new || true
chmod 600 %[2]s.new && mv %[2]s.new %[2]s
`, name, f)
	if err := s.runScript(ctx, []string{host}, script); err != nil {
		log.Debug("SyncManager.RemoveSyncClient: failed", zap.String("host", host), zap.Error(err))
		return err
	}
	s.logger.Info("Removed sync client", zap.String("resource", resource), zap.String("client", name))
	return nil
}
