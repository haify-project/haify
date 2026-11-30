package gateway

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	v1 "github.com/haify-project/haify/api/proto/v1"
	"github.com/haify-project/haify/pkg/dirsync"
	"go.uber.org/zap"
)

// Sync gateway.
//
// A directory on the gateway's data volume that Mac, Windows and Linux
// machines keep as a full local replica with haify-sync (pkg/dirsync). The
// server, haify-sync serve, runs as haify-syncd@<resource>.service bound to
// the service IP. Everything it keeps lives on the state volume — the index
// of every path and version, the client token hashes, the TLS certificate —
// so the node that takes the gateway over serves the same versions under the
// same certificate, and clients only reconnect. A client cut off by the
// switch, or by anything else, keeps working on its local copy and catches up
// when it reaches the gateway again.
//
// The chain brings the service IP up before the server, as for SMB: the
// server binds to it.

const (
	// syncBinary is the server, installed on every node by deploy-all.sh.
	syncBinary = "/opt/haify/bin/haify-sync"
	// syncUnitPath is the per-gateway server unit.
	syncUnitPath = "/etc/systemd/system/haify-syncd@.service"
)

// syncDir is where a sync gateway's state lives: on its state volume.
func syncDir(resource string) string {
	return filepath.Join(DefaultClusterPrivateMountPath, resource, "sync")
}

// syncTokensPath holds "<client>:<sha256 of token>" per client.
func syncTokensPath(resource string) string { return filepath.Join(syncDir(resource), "tokens") }

// syncEnvPath holds the listen address the unit passes to the server.
func syncEnvPath(resource string) string { return filepath.Join(syncDir(resource), "env") }

// syncRoot is the synced directory: the data volume.
func syncRoot(resource string) string { return filepath.Join(DefaultExportBasePath, resource) }

// syncUnit is the systemd unit that runs one gateway's server.
func syncUnit(resource string) string { return fmt.Sprintf("haify-syncd@%s.service", resource) }

// syncUnitContent runs the server from the gateway's state. %i is the resource.
const syncUnitContent = `[Unit]
Description=Haify sync gateway %i
After=network.target

[Service]
Type=simple
EnvironmentFile=` + DefaultClusterPrivateMountPath + `/%i/sync/env
ExecStart=` + syncBinary + ` serve --root ` + DefaultExportBasePath + `/%i --state ` + DefaultClusterPrivateMountPath + `/%i/sync --listen ${HAIFY_SYNC_LISTEN}
LimitNOFILE=65536
Restart=no
`

// syncPrereqs: the server binary on every node that may run the gateway.
func syncPrereqs() gatewayPrereqs {
	return gatewayPrereqs{
		agents:  []string{"Filesystem", "IPaddr2"},
		install: "haify-sync in " + syncBinary + " (scripts/deploy-all.sh installs it)",
		checks: []string{
			`test -x ` + syncBinary + ` || missing="$missing ` + syncBinary + `"`,
		},
	}
}

// prepareSyncNode installs the server unit.
func (m *Manager) prepareSyncNode(ctx context.Context, hosts []string) error {
	log := m.log()
	if len(hosts) == 0 {
		log.Debug("prepareSyncNode: no hosts")
		return nil
	}
	log.Debug("prepareSyncNode: installing the sync server unit", zap.Strings("hosts", hosts))
	script := fmt.Sprintf(`set -e
want=$(echo %[1]s | base64 -d)
if [ "$(cat %[2]s 2>/dev/null)" != "$want" ]; then
  printf '%%s\n' "$want" > %[2]s
  systemctl daemon-reload
fi`, base64Of(syncUnitContent), syncUnitPath)
	if err := m.runScript(ctx, hosts, script); err != nil {
		log.Debug("prepareSyncNode: install failed", zap.Strings("hosts", hosts), zap.Error(err))
		return fmt.Errorf("install the sync gateway unit: %w", err)
	}
	return nil
}

// SyncManager handles sync gateways.
type SyncManager struct {
	*Manager
}

// NewSyncManager creates a sync gateway manager.
func NewSyncManager(m *Manager) *SyncManager { return &SyncManager{Manager: m} }

// syncURL is what clients join.
func syncURL(ip string, port int) string {
	if strings.Contains(ip, ":") {
		ip = "[" + ip + "]"
	}
	return fmt.Sprintf("https://%s:%d", ip, port)
}

var fingerprintRE = regexp.MustCompile(`sha256:[0-9a-f]{64}`)

// CreateSyncGateway creates a sync gateway on a resource.
func (s *SyncManager) CreateSyncGateway(ctx context.Context, req *v1.CreateSyncGatewayRequest) (*v1.CreateSyncGatewayResponse, error) {
	log := s.log()
	begin := time.Now()
	fail := func(err error) (*v1.CreateSyncGatewayResponse, error) {
		log.Debug("SyncManager.CreateSyncGateway: failed", zap.String("resource", req.Resource), zap.Error(err))
		return &v1.CreateSyncGatewayResponse{Success: false, Message: err.Error()}, err
	}
	log.Debug("SyncManager.CreateSyncGateway: start", zap.String("resource", req.Resource),
		zap.String("service_ip", req.ServiceIp), zap.Int32("port", req.Port))
	s.logger.Info("Creating sync gateway", zap.String("resource", req.Resource), zap.String("service_ip", req.ServiceIp))
	serviceIP, err := parseServiceIP(req.ServiceIp)
	if err != nil {
		return fail(invalidArgument(fmt.Errorf("invalid service IP: %w", err)))
	}
	port := int(req.Port)
	if port == 0 {
		port = dirsync.DefaultPort
	}
	if port < 1 || port > 65535 {
		return fail(invalidArgument(fmt.Errorf("port %d out of range", port)))
	}
	if res, rerr := s.resources.GetResource(ctx, req.Resource); rerr == nil && res != nil {
		if err := s.checkGatewayPrereqs(ctx, gatewayNodes(res), syncPrereqs()); err != nil {
			return fail(err)
		}
	} else {
		log.Debug("SyncManager.CreateSyncGateway: resource lookup failed, prerequisite check skipped",
			zap.String("resource", req.Resource), zap.Error(rerr))
	}
	start := time.Now()
	if err := s.resources.EnsureGatewayVolumes(ctx, req.Resource, 2); err != nil {
		return fail(fmt.Errorf("failed to provision gateway state volume: %w", err))
	}
	log.Debug("SyncManager.CreateSyncGateway: gateway volumes ensured",
		zap.String("resource", req.Resource), zap.Duration("took", time.Since(start)))
	resInfo, err := s.resources.GetResource(ctx, req.Resource)
	if err != nil {
		return fail(fmt.Errorf("failed to get resource info: %w", err))
	}
	if len(resInfo.Volumes) < 2 {
		return fail(fmt.Errorf("sync gateway requires at least 2 volumes (got %d): one for its index, one for the files", len(resInfo.Volumes)))
	}
	drbdDevice, err := s.getDRBDDevice(ctx, req.Resource)
	if err != nil {
		log.Debug("SyncManager.CreateSyncGateway: device lookup failed, using fallback",
			zap.String("resource", req.Resource), zap.String("device", "/dev/drbd0"), zap.Error(err))
		drbdDevice = "/dev/drbd0"
	}
	stateDev, payload := clusterPrivateAndPayload(resInfo.Volumes, drbdDevice)
	dataDev := payloadDevice(payload, drbdDevice)
	log.Debug("SyncManager.CreateSyncGateway: volumes chosen",
		zap.String("resource", req.Resource), zap.String("state_device", stateDev), zap.String("data_device", dataDev))
	if err := s.ensureGatewayPrerequisites(ctx, req.Resource, resInfo.Nodes, stateDev, dataDev); err != nil {
		return fail(err)
	}
	if err := s.prepareSyncNode(ctx, gatewayNodes(resInfo)); err != nil {
		return fail(err)
	}
	// Seed the state volume on the node ensureGatewayPrerequisites promoted,
	// and create the certificate there so its fingerprint can be shown now.
	listen := fmt.Sprintf("%s:%d", serviceIP.IP, port)
	if serviceIP.IP.To4() == nil {
		listen = fmt.Sprintf("[%s]:%d", serviceIP.IP, port)
	}
	out, err := s.readOn(ctx, resInfo.Nodes[0], syncSeedScript(stateDev, listen, serviceIP.IP.String()))
	if err != nil {
		return fail(fmt.Errorf("prepare the sync gateway's state on the gateway volume: %w", err))
	}
	fingerprint := fingerprintRE.FindString(out)
	log.Debug("SyncManager.CreateSyncGateway: state seeded", zap.String("node", resInfo.Nodes[0]),
		zap.String("listen", listen), zap.String("fingerprint", fingerprint))
	config, err := generateSyncGatewayConfig(req.Resource, stateDev, dataDev, serviceIP)
	if err != nil {
		return fail(err)
	}
	pluginID := "haify-sync-" + req.Resource
	if err := s.writeReactorConfig(ctx, req.Resource, pluginID, config); err != nil {
		return fail(fmt.Errorf("failed to write config: %w", err))
	}
	url := syncURL(serviceIP.IP.String(), port)
	log.Debug("SyncManager.CreateSyncGateway: done", zap.String("resource", req.Resource), zap.String("url", url),
		zap.Duration("took", time.Since(begin)))
	return &v1.CreateSyncGatewayResponse{
		Success:     true,
		Message:     fmt.Sprintf("sync gateway created at %s (add a machine with `haify gateway sync client add`)", url),
		ConfigPath:  gatewayConfigPath(pluginID),
		Url:         url,
		Fingerprint: fingerprint,
	}, nil
}

// generateSyncGatewayConfig is the promoter: state volume, data volume,
// service IP, then the server.
func generateSyncGatewayConfig(resource, stateDev, dataDev string, ip *ServiceIP) (string, error) {
	tmpl := `# Haify Sync Gateway Configuration
# Generated by Haify Controller
# Resource: {{ .Resource }}

[[promoter]]

  [promoter.resources]

    [promoter.resources.{{ .Resource }}]
      on-drbd-demote-failure = "reboot-immediate"
      runner = "systemd"
      stop-services-on-exit = true
      target-as = "BindsTo"

      start = [
        "ocf:heartbeat:Filesystem fs_cluster_private device={{ .StateDev }} directory={{ .StatePath }} fstype=ext4 run_fsck=no force_unmount=false",
        "ocf:heartbeat:Filesystem fs_sync device={{ .DataDev }} directory={{ .Root }} fstype=ext4 run_fsck=no force_unmount=false",
        "ocf:heartbeat:IPaddr2 service_ip ip={{ .IP }} cidr_netmask={{ .Prefix }}",
        "{{ .Unit }}",
      ]
`
	zap.L().Debug("generateSyncGatewayConfig: rendering",
		zap.String("resource", resource), zap.String("state_device", stateDev), zap.String("data_device", dataDev),
		zap.String("ip", ip.IP.String()), zap.Int("prefix", ip.Prefix))
	return executeTemplate(tmpl, map[string]any{
		"Resource":  resource,
		"StateDev":  stateDev,
		"StatePath": filepath.Join(DefaultClusterPrivateMountPath, resource),
		"DataDev":   dataDev,
		"Root":      syncRoot(resource),
		"IP":        ip.IP.String(),
		"Prefix":    ip.Prefix,
		"Unit":      syncUnit(resource),
	})
}

// syncSeedScript lays out the server's state on the state volume, mounted
// for the purpose on the node holding the resource Primary, and prints the
// certificate's fingerprint. Tokens, the index and the certificate of a
// gateway created on this resource before are kept; the listen address is
// rewritten, as the service IP may have changed.
func syncSeedScript(stateDev, listen, ip string) string {
	zap.L().Debug("syncSeedScript: rendering", zap.String("state_device", stateDev), zap.String("listen", listen))
	return fmt.Sprintf(`set -e
st=$(mktemp -d)
trap 'umount "$st" 2>/dev/null; rmdir "$st"' EXIT
mount %[1]s "$st"
mkdir -p "$st/sync"
chmod 700 "$st/sync"
[ -f "$st/sync/tokens" ] || : > "$st/sync/tokens"
chmod 600 "$st/sync/tokens"
printf 'HAIFY_SYNC_LISTEN=%%s\n' %[2]s > "$st/sync/env"
%[3]s cert --state "$st/sync" --ip %[4]s
`, stateDev, shq(listen), syncBinary, shq(ip))
}
