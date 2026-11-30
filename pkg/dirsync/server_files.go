package dirsync

import (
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

// upload is one PUT.
type upload struct {
	path     string
	kind     Kind
	base     uint64
	mtimeNs  int64
	exec     bool
	wantHash string
}

// checkBase refuses a change made against a version older than the one held.
// Writing over nothing, or over a tombstone, is never a conflict: a client
// that edited a file someone else deleted brings it back.
func checkBase(cur *Entry, base uint64) error {
	if cur == nil || cur.Deleted || cur.Version == base {
		return nil
	}
	return &conflictError{current: *cur}
}

// putFile receives the content into a temporary file on the data volume
// first, without the lock, then checks the base version and renames it into
// place under the lock.
func (s *Server) putFile(up upload, body io.Reader) (Entry, error) {
	log := s.log()
	tmp, hash, size, err := s.receive(body)
	if err != nil {
		return Entry{}, err
	}
	defer func() { _ = os.Remove(tmp) }()
	if up.wantHash != "" && up.wantHash != hash {
		log.Debug("Server.putFile: content does not match its hash", zap.String("path", up.path),
			zap.String("want", up.wantHash), zap.String("got", hash))
		return Entry{}, &badRequestError{fmt.Errorf("content of %s does not match its hash", up.path)}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.Index.Get(up.path)
	if err != nil {
		return Entry{}, err
	}
	if err := checkBase(cur, up.base); err != nil {
		return Entry{}, err
	}
	if cur != nil && !cur.Deleted && cur.Kind == KindFile && cur.Hash == hash && cur.Exec == up.exec {
		log.Debug("Server.putFile: same content already held", zap.String("path", up.path), zap.Uint64("version", cur.Version))
		return *cur, nil
	}
	if err := s.ensureParents(up.path); err != nil {
		return Entry{}, err
	}
	dst := s.diskPath(up.path)
	if cur != nil && !cur.Deleted && cur.Kind == KindDir {
		if err := s.replaceDir(up.path); err != nil {
			return Entry{}, err
		}
	}
	mode := os.FileMode(0o644)
	if up.exec {
		mode = 0o755
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return Entry{}, err
	}
	mt := time.Unix(0, up.mtimeNs)
	if up.mtimeNs == 0 {
		mt = time.Now()
	}
	if err := os.Chtimes(tmp, mt, mt); err != nil {
		return Entry{}, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return Entry{}, fmt.Errorf("move %s into place: %w", up.path, err)
	}
	syncDir(filepath.Dir(dst))
	return s.Index.Put(Entry{Path: up.path, Kind: KindFile, Hash: hash, Size: size, MtimeNs: mt.UnixNano(), Exec: up.exec})
}

// replaceDir removes an empty directory a file is taking the place of.
func (s *Server) replaceDir(p string) error {
	if live, err := s.Index.LiveChildren(p); err != nil {
		return err
	} else if live {
		return errNotEmpty
	}
	if err := os.Remove(s.diskPath(p)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// receive streams body into a temporary file on the data volume, so the
// rename into place is atomic, and fsyncs it.
func (s *Server) receive(body io.Reader) (string, string, int64, error) {
	dir := filepath.Join(s.Root, MetaDir, "tmp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", 0, err
	}
	name := make([]byte, 8)
	_, _ = rand.Read(name)
	tmp := filepath.Join(dir, hex.EncodeToString(name))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", "", 0, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), body)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		s.log().Debug("Server.receive: failed", zap.Int64("bytes", n), zap.Error(err))
		return "", "", 0, &badRequestError{fmt.Errorf("receive upload: %w", err)}
	}
	return tmp, hex.EncodeToString(h.Sum(nil)), n, nil
}

// putDir creates a directory.
func (s *Server) putDir(up upload) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.Index.Get(up.path)
	if err != nil {
		return Entry{}, err
	}
	if cur != nil && !cur.Deleted && cur.Kind == KindDir {
		return *cur, nil
	}
	if err := checkBase(cur, up.base); err != nil {
		return Entry{}, err
	}
	if err := s.ensureParents(up.path); err != nil {
		return Entry{}, err
	}
	dst := s.diskPath(up.path)
	if cur != nil && !cur.Deleted && cur.Kind == KindFile {
		if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
			return Entry{}, err
		}
	}
	if err := os.Mkdir(dst, 0o755); err != nil && !os.IsExist(err) {
		return Entry{}, err
	}
	return s.Index.Put(Entry{Path: up.path, Kind: KindDir})
}

// ensureParents creates and records every missing ancestor of p. An ancestor
// that is a live file is a conflict the client resolves.
func (s *Server) ensureParents(p string) error {
	var missing []string
	for d := Parent(p); d != ""; d = Parent(d) {
		e, err := s.Index.Get(d)
		if err != nil {
			return err
		}
		if e != nil && !e.Deleted {
			if e.Kind == KindFile {
				return &conflictError{current: *e}
			}
			break
		}
		missing = append(missing, d)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		d := missing[i]
		if err := os.Mkdir(s.diskPath(d), 0o755); err != nil && !os.IsExist(err) {
			return err
		}
		// Something already there that the index does not hold must be a
		// real directory: a symlink would take the upload outside Root.
		if fi, err := os.Lstat(s.diskPath(d)); err != nil {
			return err
		} else if !fi.IsDir() {
			return &badRequestError{fmt.Errorf("%s exists on the gateway and is not a directory", d)}
		}
		if _, err := s.Index.Put(Entry{Path: d, Kind: KindDir}); err != nil {
			return err
		}
		s.log().Debug("Server.ensureParents: created", zap.String("dir", d))
	}
	return nil
}

// remove deletes p, leaving a tombstone. Deleting what is already gone
// succeeds; a directory still holding live paths is refused.
func (s *Server) remove(p string, base uint64) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.Index.Get(p)
	if err != nil {
		return Entry{}, err
	}
	if cur == nil {
		return Entry{Path: p, Kind: KindFile, Deleted: true}, nil
	}
	if cur.Deleted {
		return *cur, nil
	}
	if cur.Version != base {
		return Entry{}, &conflictError{current: *cur}
	}
	if cur.Kind == KindDir {
		if live, err := s.Index.LiveChildren(p); err != nil {
			return Entry{}, err
		} else if live {
			return Entry{}, errNotEmpty
		}
	}
	if err := os.Remove(s.diskPath(p)); err != nil && !os.IsNotExist(err) {
		return Entry{}, fmt.Errorf("delete %s: %w", p, err)
	}
	syncDir(filepath.Dir(s.diskPath(p)))
	return s.Index.Put(Entry{Path: p, Kind: cur.Kind, Deleted: true})
}

// Rescan brings the index in line with the directory on disk, as the server
// starts: after a crash between a rename and its index update, after a
// snapshot restore, or after someone changed the directory by other means.
// A file is hashed only when its size or modification time changed.
func (s *Server) Rescan() error {
	log := s.log()
	start := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = os.RemoveAll(filepath.Join(s.Root, MetaDir, "tmp"))
	seen := map[string]bool{}
	var changed, skipped int
	err := filepath.WalkDir(s.Root, func(full string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(s.Root, full)
		if rel == "." {
			return nil
		}
		p := filepath.ToSlash(rel)
		if d.Name() == MetaDir || d.Name() == "lost+found" && Parent(p) == "" {
			return filepath.SkipDir
		}
		if d.Type()&os.ModeSymlink != 0 || !d.IsDir() && !d.Type().IsRegular() {
			skipped++
			return nil
		}
		if verr := ValidatePath(p); verr != nil {
			log.Warn("sync rescan: path cannot be synced, left out", zap.String("path", p), zap.Error(verr))
			skipped++
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		seen[p] = true
		did, rerr := s.rescanOne(p, full, d)
		if rerr != nil {
			if errors.Is(rerr, ErrCaseCollision) {
				log.Warn("sync rescan: path collides with another in case, left out", zap.String("path", p))
				delete(seen, p)
				skipped++
				return nil
			}
			return rerr
		}
		if did {
			changed++
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("rescan %s: %w", s.Root, err)
	}
	var gone []Entry
	if err := s.Index.All(func(e Entry) error {
		if !e.Deleted && !seen[e.Path] {
			gone = append(gone, e)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, e := range gone {
		if _, err := s.Index.Put(Entry{Path: e.Path, Kind: e.Kind, Deleted: true}); err != nil {
			return err
		}
	}
	log.Info("sync rescan done", zap.Int("paths", len(seen)), zap.Int("changed", changed),
		zap.Int("deleted", len(gone)), zap.Int("skipped", skipped), zap.Duration("took", time.Since(start)))
	return nil
}

func (s *Server) rescanOne(p, full string, d os.DirEntry) (bool, error) {
	e, err := s.Index.Get(p)
	if err != nil {
		return false, err
	}
	if d.IsDir() {
		if e != nil && !e.Deleted && e.Kind == KindDir {
			return false, nil
		}
		_, err := s.Index.Put(Entry{Path: p, Kind: KindDir})
		return true, err
	}
	fi, err := d.Info()
	if err != nil {
		return false, err
	}
	exec := fi.Mode()&0o100 != 0
	if e != nil && !e.Deleted && e.Kind == KindFile && e.Size == fi.Size() && e.MtimeNs == fi.ModTime().UnixNano() && e.Exec == exec {
		return false, nil
	}
	hash, err := hashFile(full)
	if err != nil {
		return false, err
	}
	if e != nil && !e.Deleted && e.Kind == KindFile && e.Hash == hash && e.Exec == exec {
		// Touched, not changed: record the time so the next start skips it.
		e.MtimeNs = fi.ModTime().UnixNano()
		_, err := s.Index.Put(*e)
		return false, err
	}
	s.log().Debug("Server.rescanOne: changed on disk", zap.String("path", p), zap.Int64("size", fi.Size()))
	_, err = s.Index.Put(Entry{Path: p, Kind: KindFile, Hash: hash, Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano(), Exec: exec})
	return true, err
}

func hashFile(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// syncDir fsyncs a directory so a rename in it survives a crash. Windows
// cannot open directories for sync; it is a no-op there.
func syncDir(dir string) {
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = f.Sync()
	_ = f.Close()
}
