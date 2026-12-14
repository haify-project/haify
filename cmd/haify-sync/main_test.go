package main

import (
	"bytes"
	"crypto/tls"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/haify-project/haify/pkg/dirsync"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunHelpAndErrors(t *testing.T) {
	var out, errOut bytes.Buffer
	assert.Equal(t, 2, run(nil, &out, &errOut))
	assert.Contains(t, errOut.String(), "usage: haify-sync")

	out.Reset()
	errOut.Reset()
	assert.Equal(t, 0, run([]string{"help"}, &out, &errOut))
	assert.Contains(t, out.String(), "join <dir>")

	out.Reset()
	errOut.Reset()
	assert.Equal(t, 2, run([]string{"bogus"}, &out, &errOut))
	assert.Contains(t, errOut.String(), "unknown command")
}

func TestCmdCertCreatesAndReusesCertificate(t *testing.T) {
	state := t.TempDir()
	var out1, out2, errOut bytes.Buffer

	assert.Equal(t, 1, run([]string{"cert"}, &out1, &errOut))
	assert.Contains(t, errOut.String(), "--state")

	out1.Reset()
	errOut.Reset()
	assert.Equal(t, 0, run([]string{"cert", "--state", state, "--ip", "127.0.0.1"}, &out1, &errOut))
	assert.Contains(t, out1.String(), "sha256:")

	assert.Equal(t, 0, run([]string{"cert", "--state", state}, &out2, &errOut))
	assert.Equal(t, out1.String(), out2.String())
}

func TestJoinRunOnceAndStatusEndToEnd(t *testing.T) {
	// Start a real TLS dirsync gateway in-process.
	srvDir := t.TempDir()
	root := filepath.Join(srvDir, "data")
	require.NoError(t, os.Mkdir(root, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "hello.txt"), []byte("from-gateway"), 0o644))

	tok := "hs_cli_test_token"
	tokensFile := filepath.Join(srvDir, "tokens")
	require.NoError(t, os.WriteFile(tokensFile, []byte("mac:"+dirsync.HashToken(tok)+"\n"), 0o600))

	ix, err := dirsync.OpenIndex(filepath.Join(srvDir, "index.db"))
	require.NoError(t, err)
	defer func() { _ = ix.Close() }()

	cert, err := dirsync.EnsureCert(filepath.Join(srvDir, "tls.crt"), filepath.Join(srvDir, "tls.key"), []net.IP{net.ParseIP("127.0.0.1")})
	require.NoError(t, err)

	srv := &dirsync.Server{Root: root, Index: ix, Tokens: &dirsync.TokenStore{File: tokensFile}}
	require.NoError(t, srv.Rescan())

	hs := httptest.NewUnstartedServer(srv.Handler())
	hs.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	hs.StartTLS()
	defer hs.Close()

	// Join a fresh client directory (auto-pins fingerprint).
	clientDir := filepath.Join(t.TempDir(), "synced")
	var out, errOut bytes.Buffer
	rc := run([]string{"join", clientDir, "--server", hs.URL, "--token", tok, "--name", "test-mac"}, &out, &errOut)
	require.Equal(t, 0, rc, errOut.String())
	assert.Contains(t, out.String(), "Pinned the gateway certificate sha256:")
	assert.Contains(t, out.String(), "is joined to")

	// Status before first sync reports not synced yet.
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, run([]string{"status", clientDir}, &out, &errOut))
	assert.Contains(t, out.String(), "not synced yet")

	// Add a local file and run a single sync pass.
	require.NoError(t, os.WriteFile(filepath.Join(clientDir, "local.txt"), []byte("from-client"), 0o644))
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, run([]string{"run", "--once", clientDir}, &out, &errOut), errOut.String())

	gotGateway, err := os.ReadFile(filepath.Join(clientDir, "hello.txt"))
	require.NoError(t, err)
	assert.Equal(t, "from-gateway", string(gotGateway))

	gotClient, err := os.ReadFile(filepath.Join(root, "local.txt"))
	require.NoError(t, err)
	assert.Equal(t, "from-client", string(gotClient))

	// Status after sync reports synced.
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, run([]string{"status", clientDir}, &out, &errOut))
	assert.Contains(t, out.String(), "State:     synced")
}
