package gateway

import (
	"context"
	"strings"
	"testing"

	v1 "github.com/haify-project/haify/api/proto/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const testFingerprint = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestCreateSyncGateway(t *testing.T) {
	dep := &MockDeploymentClient{HostOutputs: map[string]string{"node1": testFingerprint + "\n"}}
	m := New(diskfulResources("files"), dep, zap.NewNop(), []string{"node1", "node2", "tb"})
	resp, err := NewSyncManager(m).CreateSyncGateway(context.Background(), &v1.CreateSyncGatewayRequest{
		Resource: "files", ServiceIp: "10.0.0.60/24",
	})
	require.NoError(t, err)
	require.True(t, resp.Success, resp.Message)
	assert.Equal(t, "https://10.0.0.60:3378", resp.Url)
	assert.Equal(t, testFingerprint, resp.Fingerprint)

	cfgPath := "/etc/drbd-reactor.d/haify-sync-files.toml"
	cfg := dep.Configs[cfgPath]
	require.NotEmpty(t, cfg)
	assert.Equal(t, []string{"node1", "node2"}, dep.ConfigHosts[cfgPath], "the promoter goes to the diskful replicas only")
	state := strings.Index(cfg, "fs_cluster_private")
	data := strings.Index(cfg, "fs_sync device=")
	ip := strings.Index(cfg, "IPaddr2 service_ip ip=10.0.0.60 cidr_netmask=24")
	unit := strings.Index(cfg, `"haify-syncd@files.service"`)
	require.True(t, state > 0 && data > 0 && ip > 0 && unit > 0, cfg)
	assert.Less(t, state, data)
	assert.Less(t, data, ip)
	assert.Less(t, ip, unit, "the server binds the service IP, so the IP must be up first")
	assert.Contains(t, cfg, "directory=/srv/gateway-exports/files")

	assert.Equal(t, []string{"node1", "node2"}, findScript(t, dep, syncUnitPath).hosts)
	assert.Contains(t, findScript(t, dep, syncBinary).script, "test -x /opt/haify/bin/haify-sync")
}

func TestCreateSyncGatewayRejectsBadInput(t *testing.T) {
	m := New(diskfulResources("files"), &MockDeploymentClient{}, zap.NewNop(), []string{"node1"})
	for _, req := range []*v1.CreateSyncGatewayRequest{
		{Resource: "files", ServiceIp: "10.0.0.60"},
		{Resource: "files", ServiceIp: "10.0.0.60/24", Port: 70000},
	} {
		_, err := NewSyncManager(m).CreateSyncGateway(context.Background(), req)
		assert.Error(t, err, "%+v", req)
	}
}

func TestSyncSeedScript(t *testing.T) {
	s := syncSeedScript("/dev/drbd1001", "10.0.0.60:3378", "10.0.0.60")
	assert.Contains(t, s, "mount /dev/drbd1001")
	assert.Contains(t, s, `[ -f "$st/sync/tokens" ] || : > "$st/sync/tokens"`, "tokens of an earlier gateway are kept")
	assert.Contains(t, s, "HAIFY_SYNC_LISTEN=%s\\n' '10.0.0.60:3378'")
	assert.Contains(t, s, `/opt/haify/bin/haify-sync cert --state "$st/sync" --ip '10.0.0.60'`)
}

func TestParseSyncInfo(t *testing.T) {
	info := parseSyncInfo("HAIFY_SYNC_LISTEN=10.0.0.60:3378\n" + testFingerprint + "\n--clients--\nmac\nwin-11\n\n")
	assert.Equal(t, "https://10.0.0.60:3378", info.URL)
	assert.Equal(t, testFingerprint, info.Fingerprint)
	assert.Equal(t, []string{"mac", "win-11"}, info.Clients)

	v6 := parseSyncInfo("HAIFY_SYNC_LISTEN=[fd00::60]:4000\n--clients--\n")
	assert.Equal(t, "https://[fd00::60]:4000", v6.URL)
	assert.Empty(t, v6.Clients)
}

func TestValidateSyncClient(t *testing.T) {
	for _, ok := range []string{"mac", "win-11", "a.b_c"} {
		assert.NoError(t, validateSyncClient(ok))
	}
	for _, bad := range []string{"", "-x", "a b", "a:b", "x'y", strings.Repeat("a", 64)} {
		assert.Error(t, validateSyncClient(bad), bad)
	}
}

func TestSyncIsAGatewayType(t *testing.T) {
	gw, live := parseGatewayConfigName("haify-sync-files.toml")
	require.NotNil(t, gw)
	assert.True(t, live)
	assert.Equal(t, "sync", gw.Type)
	assert.Equal(t, "files", gw.Resource)
	assert.Contains(t, promoterConfigPaths("files", ""), "haify-sync-files.toml")
}
