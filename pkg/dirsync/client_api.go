package dirsync

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
)

// API talks to a sync gateway.
type API struct {
	// Base is the gateway URL, https://<service-ip>:3378.
	Base  string
	Token string
	HTTP  *http.Client
}

// ErrConflict is returned by Put and Delete when the server holds a newer
// version than the base the client sent; Current is the server's entry.
type ErrConflict struct{ Current Entry }

func (e *ErrConflict) Error() string {
	return fmt.Sprintf("%s changed on the server (version %d)", e.Current.Path, e.Current.Version)
}

// ErrDirNotEmpty is returned by Delete for a directory that still holds paths
// on the server.
var ErrDirNotEmpty = errors.New("directory not empty on the server")

// ErrRejected is wrapped when the server refuses a request as invalid.
var ErrRejected = errors.New("rejected by the server")

// PinnedClient is an HTTPS client that trusts exactly the certificate with
// the given fingerprint, whatever name or address it is reached by. An empty
// fingerprint uses the system roots.
func PinnedClient(fingerprint string) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 90 * time.Second
	// A gateway that fails over takes its connections with it: a connection
	// kept open to the old node is found dead by a keepalive probe, which the
	// new holder of the service IP answers with a reset.
	tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 5 * time.Second}).DialContext
	if fingerprint != "" {
		want := strings.ToLower(fingerprint)
		tr.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			// The certificate is checked by fingerprint below, which is
			// stricter than a chain: only this one certificate is accepted.
			InsecureSkipVerify: true, //nolint:gosec // pinned by VerifyPeerCertificate
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) == 0 {
					return errors.New("server sent no certificate")
				}
				if got := Fingerprint(raw[0]); got != want {
					return fmt.Errorf("server certificate %s is not the pinned %s", got, want)
				}
				return nil
			},
		}
	}
	return &http.Client{Transport: tr}
}

// FetchFingerprint connects to a gateway and returns its certificate's
// fingerprint, for `haify-sync join` to show and pin.
func FetchFingerprint(ctx context.Context, base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	d := tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} //nolint:gosec // reading the certificate to pin it
	conn, err := d.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", errors.New("server sent no certificate")
	}
	return Fingerprint(certs[0].Raw), nil
}

func (a *API) do(ctx context.Context, method, path string, body io.Reader, hdr http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(a.Base, "/")+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	start := time.Now()
	resp, err := a.HTTP.Do(req)
	if err != nil {
		zap.L().Debug("API.do: request failed", zap.String("method", method), zap.String("path", path),
			zap.Duration("took", time.Since(start)), zap.Error(err))
		return nil, err
	}
	zap.L().Debug("API.do: answered", zap.String("method", method), zap.String("path", path),
		zap.Int("status", resp.StatusCode), zap.Duration("took", time.Since(start)))
	return resp, nil
}

func filePath(p string) string { return "/v1/files/" + escapePath(p) }

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// Info returns the server's epoch and cursor.
func (a *API) Info(ctx context.Context) (Info, error) {
	var out Info
	err := a.getJSON(ctx, "/v1/info", &out)
	return out, err
}

// Changes lists what changed after since; wait > 0 long-polls.
func (a *API) Changes(ctx context.Context, since uint64, wait time.Duration) (Changes, error) {
	var out Changes
	q := url.Values{"since": {strconv.FormatUint(since, 10)}}
	if wait > 0 {
		q.Set("wait", wait.String())
	}
	err := a.getJSON(ctx, "/v1/changes?"+q.Encode(), &out)
	return out, err
}

func (a *API) getJSON(ctx context.Context, path string, v any) error {
	resp, err := a.do(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return statusError(resp)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// Get opens a file's content; the caller closes the body.
func (a *API) Get(ctx context.Context, p string) (io.ReadCloser, Entry, error) {
	resp, err := a.do(ctx, http.MethodGet, filePath(p), nil, nil)
	if err != nil {
		return nil, Entry{}, err
	}
	if resp.StatusCode != http.StatusOK {
		defer func() { _ = resp.Body.Close() }()
		return nil, Entry{}, statusError(resp)
	}
	v, _ := strconv.ParseUint(resp.Header.Get(HeaderVersion), 10, 64)
	mt, _ := strconv.ParseInt(resp.Header.Get(HeaderMtime), 10, 64)
	return resp.Body, Entry{Path: p, Kind: KindFile, Version: v, Hash: resp.Header.Get(HeaderHash),
		Size: resp.ContentLength, MtimeNs: mt, Exec: resp.Header.Get(HeaderExec) == "1"}, nil
}

// Put uploads a file (body non-nil) or creates a directory (kind dir).
func (a *API) Put(ctx context.Context, e Entry, base uint64, body io.Reader) (Entry, error) {
	hdr := http.Header{}
	hdr.Set(HeaderKind, string(e.Kind))
	if e.Kind == KindFile {
		hdr.Set(HeaderHash, e.Hash)
		hdr.Set(HeaderMtime, strconv.FormatInt(e.MtimeNs, 10))
		if e.Exec {
			hdr.Set(HeaderExec, "1")
		}
	}
	return a.change(ctx, http.MethodPut, e.Path, base, body, hdr)
}

// Delete removes a path on the server.
func (a *API) Delete(ctx context.Context, p string, base uint64) (Entry, error) {
	return a.change(ctx, http.MethodDelete, p, base, nil, nil)
}

func (a *API) change(ctx context.Context, method, p string, base uint64, body io.Reader, hdr http.Header) (Entry, error) {
	resp, err := a.do(ctx, method, filePath(p)+"?base="+strconv.FormatUint(base, 10), body, hdr)
	if err != nil {
		return Entry{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var e Entry
	switch resp.StatusCode {
	case http.StatusOK:
		err = json.NewDecoder(resp.Body).Decode(&e)
		return e, err
	case http.StatusConflict:
		if err := json.NewDecoder(resp.Body).Decode(&e); err != nil {
			return Entry{}, err
		}
		return Entry{}, &ErrConflict{Current: e}
	case http.StatusPreconditionFailed:
		return Entry{}, ErrDirNotEmpty
	default:
		return Entry{}, statusError(resp)
	}
}

func statusError(resp *http.Response) error {
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	text := strings.TrimSpace(string(msg))
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %s %s", ErrRejected, resp.Status, text)
	}
	return fmt.Errorf("sync gateway: %s %s", resp.Status, text)
}
