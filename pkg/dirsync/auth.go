package dirsync

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// TokenStore checks bearer tokens against a file of "name:sha256-hex" lines,
// one per client. Only hashes are stored, so the file on the state volume
// gives nobody a usable token. The file is reread when it changes, so tokens
// added or removed by the controller take effect without a restart. A missing
// or unreadable file admits nobody.
type TokenStore struct {
	File string

	mu     sync.Mutex
	mtime  time.Time
	size   int64
	hashes map[string]string // hash -> name
}

// NewToken returns a new random client token.
func NewToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "hs_" + hex.EncodeToString(b), nil
}

// HashToken is what the token file stores for a token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Check validates an Authorization header and returns the client's name.
func (t *TokenStore) Check(header string) (string, bool) {
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || token == "" {
		return "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reload()
	want := HashToken(strings.TrimSpace(token))
	for h, name := range t.hashes {
		if subtle.ConstantTimeCompare([]byte(h), []byte(want)) == 1 {
			return name, true
		}
	}
	return "", false
}

func (t *TokenStore) reload() {
	fi, err := os.Stat(t.File)
	if err != nil {
		if t.hashes != nil {
			zap.L().Warn("sync token file unreadable, admitting nobody", zap.String("file", t.File), zap.Error(err))
		}
		t.hashes = nil
		return
	}
	if t.hashes != nil && fi.ModTime().Equal(t.mtime) && fi.Size() == t.size {
		return
	}
	raw, err := os.ReadFile(t.File)
	if err != nil {
		t.hashes = nil
		return
	}
	t.hashes = ParseTokens(raw)
	t.mtime, t.size = fi.ModTime(), fi.Size()
	zap.L().Debug("TokenStore.reload: read", zap.String("file", t.File), zap.Int("clients", len(t.hashes)))
}

// ParseTokens reads a token file into hash -> name.
func ParseTokens(raw []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, hash, ok := strings.Cut(line, ":")
		if !ok || len(hash) != 64 {
			continue
		}
		out[hash] = name
	}
	return out
}

// EnsureCert loads the server's certificate, creating a self-signed one on
// first start. It lives on the state volume, so every node that takes the
// gateway over presents the same certificate and clients that pinned it keep
// trusting it.
func EnsureCert(certFile, keyFile string, ips []net.IP) (tls.Certificate, error) {
	if c, err := tls.LoadX509KeyPair(certFile, keyFile); err == nil {
		return c, nil
	}
	zap.L().Info("creating the sync gateway certificate", zap.String("cert", certFile))
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "haify-sync"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(20, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  ips,
		DNSNames:     []string{"haify-sync"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	kd, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	if err := writeFileSync(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), 0o600); err != nil {
		return tls.Certificate{}, err
	}
	if err := writeFileSync(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return tls.Certificate{}, err
	}
	return tls.LoadX509KeyPair(certFile, keyFile)
}

// Fingerprint is how a client pins a server certificate: "sha256:<hex>".
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CertFileFingerprint reads a PEM certificate file and returns its fingerprint.
func CertFileFingerprint(certFile string) (string, error) {
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return "", err
	}
	b, _ := pem.Decode(raw)
	if b == nil {
		return "", fmt.Errorf("%s holds no PEM certificate", certFile)
	}
	return Fingerprint(b.Bytes), nil
}

func writeFileSync(name string, data []byte, mode os.FileMode) error {
	tmp := name + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, name)
}
