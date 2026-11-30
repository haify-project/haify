package dirsync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testToken = "hs_test"

type testServer struct {
	srv  *Server
	http *httptest.Server
	root string
	idx  string
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "data")
	require.NoError(t, os.Mkdir(root, 0o755))
	tokens := filepath.Join(dir, "tokens")
	require.NoError(t, os.WriteFile(tokens, []byte("laptop:"+HashToken(testToken)+"\n"), 0o600))
	ts := &testServer{root: root, idx: filepath.Join(dir, "index.db")}
	ts.start(t, tokens)
	return ts
}

func (ts *testServer) start(t *testing.T, tokens string) {
	t.Helper()
	ix, err := OpenIndex(ts.idx)
	require.NoError(t, err)
	ts.srv = &Server{Root: ts.root, Index: ix, Tokens: &TokenStore{File: tokens}}
	require.NoError(t, ts.srv.Rescan())
	ts.http = httptest.NewServer(ts.srv.Handler())
	t.Cleanup(func() { ts.http.Close(); _ = ix.Close() })
}

func newTestClient(t *testing.T, ts *testServer, host string) *Client {
	t.Helper()
	root := t.TempDir()
	st, err := OpenState(root)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	return &Client{Root: root, State: st, Host: host,
		API: &API{Base: ts.http.URL, Token: testToken, HTTP: http.DefaultClient},
		Now: func() time.Time { return time.Date(2026, 11, 30, 15, 4, 5, 0, time.UTC) }}
}

// bump keeps every write visible to the size+time check, whatever the
// filesystem's time resolution.
var bump = time.Now().Add(-time.Hour)

func write(t *testing.T, root, p, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(p))
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	bump = bump.Add(time.Second)
	require.NoError(t, os.Chtimes(full, bump, bump))
}

func read(t *testing.T, root, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
	require.NoError(t, err)
	return string(b)
}

func exists(root, p string) bool {
	_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p)))
	return err == nil
}

func syncOK(t *testing.T, c *Client) Report {
	t.Helper()
	rep, err := c.SyncOnce(context.Background())
	require.NoError(t, err)
	require.Empty(t, rep.Failed)
	return rep
}

func TestSyncCreatesAndEdits(t *testing.T) {
	ts := newTestServer(t)
	a, b := newTestClient(t, ts, "mac"), newTestClient(t, ts, "win")

	write(t, a.Root, "docs/plan.txt", "v1")
	write(t, a.Root, "top.md", "hello")
	require.NoError(t, os.MkdirAll(filepath.Join(a.Root, "empty", "inner"), 0o755))
	rep := syncOK(t, a)
	assert.Equal(t, 2, rep.Uploaded)

	syncOK(t, b)
	assert.Equal(t, "v1", read(t, b.Root, "docs/plan.txt"))
	assert.Equal(t, "hello", read(t, b.Root, "top.md"))
	assert.True(t, exists(b.Root, "empty/inner"))
	assert.Equal(t, "v1", read(t, ts.root, "docs/plan.txt"))

	write(t, b.Root, "docs/plan.txt", "v2 from b")
	syncOK(t, b)
	syncOK(t, a)
	assert.Equal(t, "v2 from b", read(t, a.Root, "docs/plan.txt"))

	// Nothing left to do on either side.
	assert.Equal(t, Report{Cursor: syncOK(t, a).Cursor}, syncOK(t, a))
}

func TestSyncConflictKeepsBoth(t *testing.T) {
	ts := newTestServer(t)
	a, b := newTestClient(t, ts, "mac"), newTestClient(t, ts, "win")
	write(t, a.Root, "report.txt", "base")
	syncOK(t, a)
	syncOK(t, b)

	// Both edit while apart; a reaches the gateway first.
	write(t, a.Root, "report.txt", "edit from a")
	write(t, b.Root, "report.txt", "edit from b, longer")
	syncOK(t, a)
	rep := syncOK(t, b)
	require.Len(t, rep.Conflicts, 1)
	cp := "report (conflict win 2026-11-30 150405).txt"
	assert.Equal(t, cp, rep.Conflicts[0])
	assert.Equal(t, "edit from a", read(t, b.Root, "report.txt"))
	assert.Equal(t, "edit from b, longer", read(t, b.Root, cp))

	syncOK(t, a)
	assert.Equal(t, "edit from a", read(t, a.Root, "report.txt"))
	assert.Equal(t, "edit from b, longer", read(t, a.Root, cp))
}

func TestSyncDeletes(t *testing.T) {
	ts := newTestServer(t)
	a, b := newTestClient(t, ts, "mac"), newTestClient(t, ts, "win")
	write(t, a.Root, "d/x/1.txt", "1")
	write(t, a.Root, "d/2.txt", "2")
	write(t, a.Root, "keep.txt", "k")
	syncOK(t, a)
	syncOK(t, b)

	require.NoError(t, os.RemoveAll(filepath.Join(a.Root, "d")))
	syncOK(t, a)
	assert.False(t, exists(ts.root, "d"))
	syncOK(t, b)
	assert.False(t, exists(b.Root, "d"))
	assert.True(t, exists(b.Root, "keep.txt"))
	// Removed files are kept in b's trash.
	assert.Equal(t, "1", read(t, b.Root, ".haify-sync/trash/2026-11-30/d/x/1.txt"))
}

func TestSyncEditBeatsDelete(t *testing.T) {
	ts := newTestServer(t)
	a, b := newTestClient(t, ts, "mac"), newTestClient(t, ts, "win")
	write(t, a.Root, "f.txt", "v1")
	syncOK(t, a)
	syncOK(t, b)

	require.NoError(t, os.Remove(filepath.Join(a.Root, "f.txt")))
	write(t, b.Root, "f.txt", "v2 edited")
	syncOK(t, b) // edit reaches the server first
	syncOK(t, a) // a's delete is refused and the edit comes back
	assert.Equal(t, "v2 edited", read(t, a.Root, "f.txt"))

	// The other order: delete first, then a client that edited.
	require.NoError(t, os.Remove(filepath.Join(a.Root, "f.txt")))
	write(t, b.Root, "f.txt", "v3 edited again")
	syncOK(t, a)
	assert.False(t, exists(ts.root, "f.txt"))
	syncOK(t, b)
	assert.Equal(t, "v3 edited again", read(t, ts.root, "f.txt"))
	syncOK(t, a)
	assert.Equal(t, "v3 edited again", read(t, a.Root, "f.txt"))
}

func TestSyncRenameAndDirInDeletedDir(t *testing.T) {
	ts := newTestServer(t)
	a, b := newTestClient(t, ts, "mac"), newTestClient(t, ts, "win")
	write(t, a.Root, "old/name.txt", "content")
	syncOK(t, a)
	syncOK(t, b)

	require.NoError(t, os.Rename(filepath.Join(a.Root, "old"), filepath.Join(a.Root, "new")))
	syncOK(t, a)
	syncOK(t, b)
	assert.False(t, exists(b.Root, "old"))
	assert.Equal(t, "content", read(t, b.Root, "new/name.txt"))

	// b adds a file to a directory a deletes at the same time: the
	// directory stays, with the new file.
	require.NoError(t, os.RemoveAll(filepath.Join(a.Root, "new")))
	write(t, b.Root, "new/added.txt", "added")
	syncOK(t, a)
	syncOK(t, b)
	assert.Equal(t, "added", read(t, b.Root, "new/added.txt"))
	assert.Equal(t, "added", read(t, ts.root, "new/added.txt"))
	syncOK(t, a)
	assert.Equal(t, "added", read(t, a.Root, "new/added.txt"))
}

func TestSyncOfflineKeepsLocalWork(t *testing.T) {
	ts := newTestServer(t)
	a := newTestClient(t, ts, "mac")
	write(t, a.Root, "f.txt", "v1")
	syncOK(t, a)

	ts.http.Close()
	write(t, a.Root, "f.txt", "offline edit")
	write(t, a.Root, "new.txt", "made offline")
	_, err := a.SyncOnce(context.Background())
	require.ErrorIs(t, err, ErrOffline)
	assert.Equal(t, "offline edit", read(t, a.Root, "f.txt"))

	// The gateway comes back (here: after a failover, the same state).
	ts.http = httptest.NewServer(ts.srv.Handler())
	a.API.Base = ts.http.URL
	syncOK(t, a)
	assert.Equal(t, "offline edit", read(t, ts.root, "f.txt"))
	assert.Equal(t, "made offline", read(t, ts.root, "new.txt"))
}

func TestServerRescanAndEpoch(t *testing.T) {
	ts := newTestServer(t)
	a := newTestClient(t, ts, "mac")
	write(t, a.Root, "f.txt", "v1")
	write(t, a.Root, "g.txt", "same")
	syncOK(t, a)

	// Changed behind the server's back, then a restart.
	write(t, ts.root, "f.txt", "changed on disk")
	require.NoError(t, ts.srv.Rescan())
	syncOK(t, a)
	assert.Equal(t, "changed on disk", read(t, a.Root, "f.txt"))

	// The index is lost (a new epoch); the client matches by content and
	// creates no conflicts.
	ts.http.Close()
	require.NoError(t, ts.srv.Index.Close())
	require.NoError(t, os.Remove(ts.idx))
	ts.start(t, ts.srv.Tokens.File)
	a.API.Base = ts.http.URL
	rep := syncOK(t, a)
	assert.Empty(t, rep.Conflicts)
	assert.Zero(t, rep.Uploaded+rep.Fetched)
	assert.Equal(t, "changed on disk", read(t, a.Root, "f.txt"))
}

func TestServerRejects(t *testing.T) {
	ts := newTestServer(t)
	api := &API{Base: ts.http.URL, Token: testToken, HTTP: http.DefaultClient}
	ctx := context.Background()
	_, err := api.Put(ctx, Entry{Path: "Foo.txt", Kind: KindFile, Hash: HashToken("x")}, 0, strings.NewReader("x"))
	require.NoError(t, err)
	_, err = api.Put(ctx, Entry{Path: "foo.TXT", Kind: KindFile, Hash: HashToken("y")}, 0, strings.NewReader("y"))
	require.ErrorIs(t, err, ErrRejected)
	_, err = api.Put(ctx, Entry{Path: "bad.txt", Kind: KindFile, Hash: HashToken("nope")}, 0, strings.NewReader("x"))
	require.ErrorIs(t, err, ErrRejected)

	bad := &API{Base: ts.http.URL, Token: "wrong", HTTP: http.DefaultClient}
	_, err = bad.Info(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}

func TestValidatePath(t *testing.T) {
	for _, ok := range []string{"a", "a/b.txt", "中文/文件.md", ".bashrc", "a b/c"} {
		assert.NoError(t, ValidatePath(ok), ok)
	}
	for _, bad := range []string{"", "/a", "a/../b", "a//b", "a\\b", "con.txt", "a/LPT1", "x:y", "trail.", "trail ",
		".haify-sync/x", "é"} {
		assert.Error(t, ValidatePath(bad), bad)
	}
}

func TestConflictName(t *testing.T) {
	at := time.Date(2026, 11, 30, 15, 4, 5, 0, time.UTC)
	assert.Equal(t, "d/a (conflict mac 2026-11-30 150405).txt", ConflictName("d/a.txt", "mac", at))
	assert.Equal(t, ".bashrc (conflict w1 2026-11-30 150405)", ConflictName(".bashrc", "w:1", at))
}

func TestSettleCapsABurst(t *testing.T) {
	s := newSettle(2*time.Second, 10*time.Second)
	defer s.timer.Stop()
	t0 := time.Now()
	// A change every second for a minute: the pass may wait for quiet, but
	// not past the cap.
	for i := range 60 {
		s.event(t0.Add(time.Duration(i) * time.Second))
		if s.deadlined {
			assert.LessOrEqual(t, i, 9, "the cap is armed within the first 10 seconds")
			return
		}
	}
	t.Fatal("a continuous burst never armed the cap")
}

func TestSettleFiresOnQuiet(t *testing.T) {
	s := newSettle(20*time.Millisecond, time.Second)
	s.event(time.Now())
	select {
	case <-s.timer.C:
		s.fired()
	case <-time.After(time.Second):
		t.Fatal("no pass after the changes settled")
	}
	assert.False(t, s.pending)
}

func TestServerRefusesSymlinkedParent(t *testing.T) {
	ts := newTestServer(t)
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(ts.root, "escape")))
	api := &API{Base: ts.http.URL, Token: testToken, HTTP: http.DefaultClient}
	_, err := api.Put(context.Background(), Entry{Path: "escape/x.txt", Kind: KindFile, Hash: HashToken("x")}, 0, strings.NewReader("x"))
	require.ErrorIs(t, err, ErrRejected)
	_, err = os.Stat(filepath.Join(outside, "x.txt"))
	assert.True(t, os.IsNotExist(err), "nothing may be written through the symlink")
}
