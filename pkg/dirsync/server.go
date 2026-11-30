package dirsync

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"go.uber.org/zap"
)

// Server serves one synced directory.
type Server struct {
	// Root is the directory being synced: the gateway's data volume.
	Root   string
	Index  *Index
	Tokens *TokenStore
	Log    *zap.Logger

	// mu serializes every change: the check against the client's base
	// version, the rename into place and the index update are one step.
	mu sync.Mutex
	// changed is closed and replaced after every change, waking long polls.
	changedMu sync.Mutex
	changed   chan struct{}
}

// maxPage is the largest page of changes one request returns.
const maxPage = 1000

// maxWait bounds a long poll.
const maxWait = 60 * time.Second

func (s *Server) log() *zap.Logger {
	if s.Log != nil {
		return s.Log
	}
	return zap.L()
}

// Handler is the HTTP API, authenticated by bearer token.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", s.handleInfo)
	mux.HandleFunc("GET /v1/changes", s.handleChanges)
	mux.HandleFunc("GET /v1/files/{path...}", s.handleGet)
	mux.HandleFunc("PUT /v1/files/{path...}", s.handlePut)
	mux.HandleFunc("DELETE /v1/files/{path...}", s.handleDelete)
	return s.auth(mux)
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := s.Tokens.Check(r.Header.Get("Authorization"))
		if !ok {
			s.log().Debug("Server.auth: rejected", zap.String("remote", r.RemoteAddr), zap.String("path", r.URL.Path),
				zap.Bool("has_token", r.Header.Get("Authorization") != ""))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		s.log().Debug("Server.auth: accepted", zap.String("client", name), zap.String("method", r.Method),
			zap.String("path", r.URL.Path))
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	cur, err := s.Index.Cursor()
	if err != nil {
		s.fail(w, "handleInfo", err)
		return
	}
	writeJSON(w, http.StatusOK, Info{Epoch: s.Index.Epoch(), Cursor: cur})
}

func (s *Server) handleChanges(w http.ResponseWriter, r *http.Request) {
	log := s.log()
	since, _ := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > maxPage {
		limit = maxPage
	}
	wait, _ := time.ParseDuration(r.URL.Query().Get("wait"))
	if wait > maxWait {
		wait = maxWait
	}
	// Take the wake-up channel before reading, so a change landing between
	// the read and the wait is not missed.
	ch := s.changedChan()
	out, err := s.Index.Changes(since, limit)
	if err != nil {
		s.fail(w, "handleChanges", err)
		return
	}
	if len(out.Entries) == 0 && wait > 0 {
		log.Debug("Server.handleChanges: nothing new, waiting", zap.Uint64("since", since), zap.Duration("wait", wait))
		select {
		case <-ch:
		case <-time.After(wait):
		case <-r.Context().Done():
			return
		}
		if out, err = s.Index.Changes(since, limit); err != nil {
			s.fail(w, "handleChanges", err)
			return
		}
	}
	log.Debug("Server.handleChanges: listed", zap.Uint64("since", since), zap.Int("count", len(out.Entries)),
		zap.Uint64("cursor", out.Cursor), zap.Bool("more", out.More))
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	p := r.PathValue("path")
	if err := ValidatePath(p); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Open under the lock so the headers and the bytes are the same version:
	// a later rename replaces the name, not the file already open.
	s.mu.Lock()
	e, err := s.Index.Get(p)
	var f *os.File
	if err == nil && e != nil && !e.Deleted && e.Kind == KindFile {
		f, err = os.Open(s.diskPath(p))
	}
	s.mu.Unlock()
	if err != nil {
		s.fail(w, "handleGet", err)
		return
	}
	if f == nil {
		s.log().Debug("Server.handleGet: not a live file", zap.String("path", p))
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer func() { _ = f.Close() }()
	setEntryHeaders(w.Header(), *e)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(e.Size, 10))
	n, err := io.Copy(w, f)
	s.log().Debug("Server.handleGet: served", zap.String("path", p), zap.Uint64("version", e.Version),
		zap.Int64("bytes", n), zap.Error(err))
}

func (s *Server) handlePut(w http.ResponseWriter, r *http.Request) {
	p := r.PathValue("path")
	if err := ValidatePath(p); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	base, _ := strconv.ParseUint(r.URL.Query().Get("base"), 10, 64)
	kind := Kind(r.Header.Get(HeaderKind))
	if kind == "" {
		kind = KindFile
	}
	mtime, _ := strconv.ParseInt(r.Header.Get(HeaderMtime), 10, 64)
	up := upload{path: p, kind: kind, base: base, mtimeNs: mtime,
		exec: r.Header.Get(HeaderExec) == "1", wantHash: r.Header.Get(HeaderHash)}
	s.log().Debug("Server.handlePut: start", zap.String("path", p), zap.String("kind", string(kind)),
		zap.Uint64("base", base), zap.Int64("content_length", r.ContentLength))
	var e Entry
	var err error
	switch kind {
	case KindDir:
		e, err = s.putDir(up)
	case KindFile:
		e, err = s.putFile(up, r.Body)
	default:
		http.Error(w, "unknown kind "+string(kind), http.StatusBadRequest)
		return
	}
	s.answer(w, "handlePut", e, err)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	p := r.PathValue("path")
	if err := ValidatePath(p); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	base, _ := strconv.ParseUint(r.URL.Query().Get("base"), 10, 64)
	s.log().Debug("Server.handleDelete: start", zap.String("path", p), zap.Uint64("base", base))
	e, err := s.remove(p, base)
	s.answer(w, "handleDelete", e, err)
}

// conflictError carries the server's current entry back to the client.
type conflictError struct{ current Entry }

func (c *conflictError) Error() string { return "version conflict" }

// errNotEmpty refuses to delete a directory that still holds live paths.
var errNotEmpty = errors.New("directory is not empty")

// errBadRequest wraps a client error.
type badRequestError struct{ err error }

func (b *badRequestError) Error() string { return b.err.Error() }

func (s *Server) answer(w http.ResponseWriter, op string, e Entry, err error) {
	var ce *conflictError
	var br *badRequestError
	switch {
	case err == nil:
		s.notify()
		writeJSON(w, http.StatusOK, e)
	case errors.As(err, &ce):
		s.log().Debug("Server."+op+": conflict", zap.String("path", ce.current.Path), zap.Uint64("current", ce.current.Version))
		writeJSON(w, http.StatusConflict, ce.current)
	case errors.Is(err, errNotEmpty):
		http.Error(w, err.Error(), http.StatusPreconditionFailed)
	case errors.Is(err, ErrCaseCollision), errors.Is(err, ErrInvalidPath), errors.As(err, &br):
		s.log().Debug("Server."+op+": refused", zap.Error(err))
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		s.fail(w, op, err)
	}
}

func (s *Server) fail(w http.ResponseWriter, op string, err error) {
	s.log().Warn("sync request failed", zap.String("op", op), zap.Error(err))
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func (s *Server) changedChan() chan struct{} {
	s.changedMu.Lock()
	defer s.changedMu.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.changed
}

func (s *Server) notify() {
	s.changedMu.Lock()
	defer s.changedMu.Unlock()
	if s.changed != nil {
		close(s.changed)
	}
	s.changed = make(chan struct{})
}

func (s *Server) diskPath(p string) string { return filepath.Join(s.Root, filepath.FromSlash(p)) }

func setEntryHeaders(h http.Header, e Entry) {
	h.Set(HeaderVersion, strconv.FormatUint(e.Version, 10))
	h.Set(HeaderHash, e.Hash)
	h.Set(HeaderMtime, strconv.FormatInt(e.MtimeNs, 10))
	if e.Exec {
		h.Set(HeaderExec, "1")
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
