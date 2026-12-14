package dirsync

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTokenStoreReloadAndValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tokens")
	store := &TokenStore{File: path}

	// Missing file admits nobody.
	_, ok := store.Check("Bearer anything")
	assert.False(t, ok)

	tok1, err := NewToken()
	require.NoError(t, err)
	assert.True(t, len(tok1) > 10 && tok1[:3] == "hs_")

	content := "# comment\n\nmalformed\nshort:abc\nlaptop:" + HashToken(tok1) + "\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	name, ok := store.Check("Bearer " + tok1)
	assert.True(t, ok)
	assert.Equal(t, "laptop", name)

	_, ok = store.Check("Basic " + tok1)
	assert.False(t, ok)
	_, ok = store.Check("Bearer wrong")
	assert.False(t, ok)

	// Hot reload picks up added/revoked tokens without a restart.
	tok2, err := NewToken()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("desktop:"+HashToken(tok2)+"\n"), 0o600))
	future := time.Now().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(path, future, future))

	_, ok = store.Check("Bearer " + tok1)
	assert.False(t, ok)
	name, ok = store.Check("Bearer " + tok2)
	assert.True(t, ok)
	assert.Equal(t, "desktop", name)

	// Removing the file immediately revokes everyone.
	require.NoError(t, os.Remove(path))
	_, ok = store.Check("Bearer " + tok2)
	assert.False(t, ok)
}

func TestEnsureCertPinningAndFetchFingerprint(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "tls.crt")
	keyPath := filepath.Join(dir, "tls.key")

	cert1, err := EnsureCert(certPath, keyPath, []net.IP{net.ParseIP("127.0.0.1")})
	require.NoError(t, err)
	fp1 := Fingerprint(cert1.Certificate[0])
	assert.Contains(t, fp1, "sha256:")

	// Second call reuses the persisted certificate.
	cert2, err := EnsureCert(certPath, keyPath, []net.IP{net.ParseIP("127.0.0.1")})
	require.NoError(t, err)
	assert.Equal(t, fp1, Fingerprint(cert2.Certificate[0]))

	fileFP, err := CertFileFingerprint(certPath)
	require.NoError(t, err)
	assert.Equal(t, fp1, fileFP)

	// Invalid PEM returns an error.
	badPEM := filepath.Join(dir, "bad.crt")
	require.NoError(t, os.WriteFile(badPEM, []byte("not pem"), 0o600))
	_, err = CertFileFingerprint(badPEM)
	assert.Error(t, err)

	// Serve HTTPS with the generated cert and verify FetchFingerprint + PinnedClient.
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert1}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()

	gotFP, err := FetchFingerprint(context.Background(), srv.URL)
	require.NoError(t, err)
	assert.Equal(t, fp1, gotFP)

	resp, err := PinnedClient(fp1).Get(srv.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// Wrong fingerprint must be rejected.
	_, err = PinnedClient("sha256:0000").Get(srv.URL)
	assert.Error(t, err)
}

func TestConfigAndStatusPersistence(t *testing.T) {
	root := t.TempDir()
	_, err := LoadConfig(root)
	assert.Error(t, err)

	want := Config{
		Server:      "https://10.0.0.200:3378",
		Token:       "hs_secret",
		Fingerprint: "sha256:abcd",
		Host:        "macbook",
	}
	require.NoError(t, SaveConfig(root, want))
	got, err := LoadConfig(root)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	now := time.Now().UTC().Truncate(time.Second)
	st := Status{
		State:    "synced",
		Server:   want.Server,
		LastSync: now,
		LastTry:  now,
		Uploaded: 3,
		Fetched:  1,
	}
	WriteStatus(root, st)
	readBack, err := ReadStatus(root)
	require.NoError(t, err)
	assert.Equal(t, st.State, readBack.State)
	assert.Equal(t, st.Uploaded, readBack.Uploaded)
	assert.Equal(t, st.Fetched, readBack.Fetched)
}
