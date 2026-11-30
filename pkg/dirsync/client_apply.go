package dirsync

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"go.uber.org/zap"
)

// errChangedMeanwhile: the local path changed between the scan and the step
// that would have replaced it. Nothing is touched; the next pass sees it.
var errChangedMeanwhile = errors.New("changed locally during the pass")

// trashDays is how long files removed because the server deleted them are
// kept in <dir>/.haify-sync/trash.
const trashDays = 30

func (c *Client) localPath(p string, l *Local) string {
	if l != nil {
		return filepath.Join(c.Root, l.Rel)
	}
	return filepath.Join(c.Root, filepath.FromSlash(p))
}

func (c *Client) apply(ctx context.Context, it *item, rep *Report) error {
	switch it.act {
	case actAdopt:
		return c.adopt(it)
	case actForget:
		return c.State.Delete(it.path)
	case actFetch:
		if it.local != nil && it.local.Kind != it.remote.Kind {
			if err := c.removeLocal(it); err != nil {
				return err
			}
		}
		return c.fetch(ctx, it, rep)
	case actRemoveLocal:
		err := c.removeLocal(it)
		if errors.Is(err, errLocalNotEmpty) {
			// New files were made in a directory the server deleted: keep
			// the directory, on both sides.
			c.log().Debug("Client.apply: directory deleted on the server still holds local files, keeping it",
				zap.String("path", it.path))
			return c.push(ctx, it, rep)
		}
		if err == nil {
			rep.Deleted++
		}
		return err
	case actPush:
		return c.push(ctx, it, rep)
	case actDeleteRemote:
		return c.deleteRemote(ctx, it, rep)
	case actConflict:
		return c.conflict(ctx, it, rep)
	}
	return nil
}

// adopt records that both sides already agree.
func (c *Client) adopt(it *item) error {
	r := it.remote
	rec := Record{Kind: r.Kind, Version: r.Version, Hash: r.Hash, Size: r.Size, Exec: r.Exec}
	if it.local != nil {
		rec.Size, rec.MtimeNs = it.local.Size, it.local.MtimeNs
		if execBitSupported {
			rec.Exec = it.local.Exec
		}
	}
	return c.State.Put(it.path, rec)
}

// fetch makes the local path what the server holds.
func (c *Client) fetch(ctx context.Context, it *item, rep *Report) error {
	r := it.remote
	dst := c.localPath(it.path, it.local)
	if r.Kind == KindDir {
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		return c.State.Put(it.path, Record{Kind: KindDir, Version: r.Version})
	}
	body, got, err := c.API.Get(ctx, it.path)
	if err != nil {
		if errors.Is(err, ErrRejected) {
			// Deleted or replaced since the change feed was read.
			return errChangedMeanwhile
		}
		return err
	}
	defer func() { _ = body.Close() }()
	tmp, hash, err := c.receive(body)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if hash != got.Hash {
		return fmt.Errorf("download of %s does not match its hash", it.path)
	}
	if execBitSupported {
		mode := os.FileMode(0o644)
		if got.Exec {
			mode = 0o755
		}
		_ = os.Chmod(tmp, mode)
	}
	if got.MtimeNs != 0 {
		mt := time.Unix(0, got.MtimeNs)
		_ = os.Chtimes(tmp, mt, mt)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if !unchangedSince(dst, it.local) {
		return errChangedMeanwhile
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("move %s into place: %w", it.path, err)
	}
	fi, err := os.Stat(dst)
	if err != nil {
		return err
	}
	rep.Fetched++
	c.log().Debug("Client.fetch: fetched", zap.String("path", it.path), zap.Uint64("version", got.Version), zap.Int64("bytes", fi.Size()))
	return c.State.Put(it.path, Record{Kind: KindFile, Version: got.Version, Hash: got.Hash, Size: fi.Size(),
		MtimeNs: fi.ModTime().UnixNano(), Exec: got.Exec})
}

// unchangedSince: the local path is still what the scan saw.
func unchangedSince(full string, l *Local) bool {
	fi, err := os.Lstat(full)
	if l == nil {
		return os.IsNotExist(err)
	}
	if err != nil {
		return false
	}
	if l.Kind == KindDir {
		return fi.IsDir()
	}
	return fi.Mode().IsRegular() && fi.Size() == l.Size && fi.ModTime().UnixNano() == l.MtimeNs
}

// receive streams a download into the local reserved directory, on the same
// filesystem as its destination so the rename into place is atomic.
func (c *Client) receive(body io.Reader) (string, string, error) {
	dir := MetaPath(c.Root, "tmp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	name := make([]byte, 8)
	_, _ = rand.Read(name)
	tmp := filepath.Join(dir, hex.EncodeToString(name))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), body)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return "", "", err
	}
	return tmp, hex.EncodeToString(h.Sum(nil)), nil
}

// push sends the local path to the server.
func (c *Client) push(ctx context.Context, it *item, rep *Report) error {
	base := uint64(0)
	switch {
	case it.rec != nil:
		base = it.rec.Version
	case it.remote != nil:
		base = it.remote.Version
	}
	if it.remote != nil && it.remote.Deleted {
		base = it.remote.Version
	}
	l := it.local
	if l == nil {
		return nil
	}
	if l.Kind == KindDir {
		e, err := c.API.Put(ctx, Entry{Path: it.path, Kind: KindDir}, base, nil)
		if err != nil {
			return c.pushFailed(ctx, it, rep, err)
		}
		return c.State.Put(it.path, Record{Kind: KindDir, Version: e.Version})
	}
	full := c.localPath(it.path, l)
	if it.hash == "" {
		h, err := hashFile(full)
		if err != nil {
			return err
		}
		it.hash = h
	}
	exec := l.Exec
	if !execBitSupported && it.rec != nil {
		exec = it.rec.Exec
	}
	f, err := os.Open(full)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	e, err := c.API.Put(ctx, Entry{Path: it.path, Kind: KindFile, Hash: it.hash, MtimeNs: l.MtimeNs, Exec: exec}, base, f)
	if err != nil {
		return c.pushFailed(ctx, it, rep, err)
	}
	if !unchangedSince(full, l) {
		// Edited while uploading: what was sent is recorded, the edit goes
		// up next pass.
		c.log().Debug("Client.push: edited during upload", zap.String("path", it.path))
	}
	rep.Uploaded++
	c.log().Debug("Client.push: uploaded", zap.String("path", it.path), zap.Uint64("version", e.Version), zap.Int64("bytes", l.Size))
	return c.State.Put(it.path, Record{Kind: KindFile, Version: e.Version, Hash: it.hash, Size: l.Size, MtimeNs: l.MtimeNs, Exec: exec})
}

// pushFailed turns a refused upload into a conflict resolution: the server
// changed the path since this client last saw it.
func (c *Client) pushFailed(ctx context.Context, it *item, rep *Report, err error) error {
	var ce *ErrConflict
	if !errors.As(err, &ce) {
		return err
	}
	cur := ce.Current
	it.remote = &cur
	if c.sameContent(it) {
		return c.adopt(it)
	}
	if cur.Kind == KindFile && it.local.Kind == KindFile || cur.Kind != it.local.Kind {
		return c.conflict(ctx, it, rep)
	}
	return c.adopt(it) // both directories
}

// deleteRemote deletes on the server what was deleted locally.
func (c *Client) deleteRemote(ctx context.Context, it *item, rep *Report) error {
	_, err := c.API.Delete(ctx, it.path, it.rec.Version)
	var ce *ErrConflict
	switch {
	case err == nil:
		rep.Deleted++
		return c.State.Delete(it.path)
	case errors.As(err, &ce):
		// Changed on the server after this client last saw it: the edit
		// wins over the delete, so it comes back.
		cur := ce.Current
		it.remote = &cur
		return c.fetch(ctx, it, rep)
	case errors.Is(err, ErrDirNotEmpty):
		// Someone added to the directory meanwhile; it stays, and its new
		// contents arrive with the next pass.
		return os.MkdirAll(c.localPath(it.path, nil), 0o755)
	}
	return err
}

// conflict keeps both versions: the local one is renamed to a conflict copy
// and uploaded as a new path, and the server's takes the original name.
func (c *Client) conflict(ctx context.Context, it *item, rep *Report) error {
	l := it.local
	cp := ConflictName(it.path, c.Host, c.now())
	src := c.localPath(it.path, l)
	dst := filepath.Join(c.Root, filepath.FromSlash(cp))
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("conflict copy %s already exists", cp)
	}
	if err := os.Rename(src, dst); err != nil {
		return fmt.Errorf("keep local %s as %s: %w", it.path, cp, err)
	}
	c.log().Warn("sync conflict: kept both versions", zap.String("path", it.path), zap.String("local_copy", cp))
	rep.Conflicts = append(rep.Conflicts, cp)
	if l.Kind == KindFile {
		moved := *l
		moved.Rel = filepath.FromSlash(cp)
		if err := c.push(ctx, &item{path: cp, act: actPush, local: &moved, hash: it.hash}, rep); err != nil {
			return err
		}
	}
	// A renamed directory's contents are uploaded by the next pass's scan.
	fetchIt := &item{path: it.path, act: actFetch, remote: it.remote}
	return c.fetch(ctx, fetchIt, rep)
}

// errLocalNotEmpty: a directory to remove still holds files.
var errLocalNotEmpty = errors.New("local directory not empty")

// removeLocal removes a path the server deleted. Files go to the trash in
// the reserved directory rather than away, for trashDays.
func (c *Client) removeLocal(it *item) error {
	l := it.local
	if l == nil {
		return c.State.Delete(it.path)
	}
	full := c.localPath(it.path, l)
	if !unchangedSince(full, l) {
		return errChangedMeanwhile
	}
	if l.Kind == KindDir {
		if err := os.Remove(full); err != nil {
			if os.IsNotExist(err) {
				return c.State.Delete(it.path)
			}
			return errLocalNotEmpty
		}
		return c.State.Delete(it.path)
	}
	trash := MetaPath(c.Root, "trash", c.now().Format("2006-01-02"), l.Rel)
	if err := os.MkdirAll(filepath.Dir(trash), 0o700); err != nil {
		return err
	}
	_ = os.Remove(trash)
	if err := os.Rename(full, trash); err != nil {
		return fmt.Errorf("move %s to the trash: %w", it.path, err)
	}
	c.log().Debug("Client.removeLocal: deleted on the server, moved to the trash", zap.String("path", it.path))
	return c.State.Delete(it.path)
}

// purgeTrash drops trash days older than trashDays.
func (c *Client) purgeTrash() {
	dir := MetaPath(c.Root, "trash")
	days, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := c.now().AddDate(0, 0, -trashDays)
	for _, d := range days {
		t, err := time.Parse("2006-01-02", d.Name())
		if err != nil || !t.Before(cutoff) {
			continue
		}
		c.log().Debug("Client.purgeTrash: removing", zap.String("day", d.Name()))
		_ = os.RemoveAll(filepath.Join(dir, d.Name()))
	}
}
