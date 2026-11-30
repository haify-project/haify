package dirsync

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	"go.uber.org/zap"
)

// RunOptions tunes Run.
type RunOptions struct {
	// Debounce is how long local changes settle before a pass.
	Debounce time.Duration
	// Full is the longest time between two passes when nothing is heard.
	Full time.Duration
	// MaxBackoff caps the wait between attempts while offline.
	MaxBackoff time.Duration
}

func (o *RunOptions) defaults() {
	if o.Debounce <= 0 {
		o.Debounce = 2 * time.Second
	}
	if o.Full <= 0 {
		o.Full = 5 * time.Minute
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = time.Minute
	}
}

// Run keeps the directory in sync until ctx ends. A pass runs when local
// files change (after Debounce), when the server reports a change (long
// poll), and at least every Full. While the gateway cannot be reached the
// local directory keeps working; passes are retried with backoff and catch up
// on everything once it answers.
func (c *Client) Run(ctx context.Context, opt RunOptions) error {
	opt.defaults()
	log := c.log()
	wake := make(chan struct{}, 1)
	poke := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		log.Warn("sync: no filesystem notifications, falling back to periodic scans", zap.Error(err))
	} else {
		defer func() { _ = w.Close() }()
		c.watchTree(w, c.Root)
		go c.watchLoop(ctx, w, opt.Debounce, poke)
	}
	go c.pollLoop(ctx, poke)

	backoff := time.Second
	for {
		rep, err := c.SyncOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		st := c.RecordStatus(rep, err)
		next := opt.Full
		switch st.State {
		case "offline":
			next, backoff = backoff, min(backoff*2, opt.MaxBackoff)
			log.Info("sync gateway unreachable, working locally", zap.Duration("retry_in", next), zap.Error(err))
		case "error":
			if err != nil {
				next, backoff = backoff, min(backoff*2, opt.MaxBackoff)
				log.Warn("sync pass failed", zap.Error(err))
			} else {
				next = 10 * time.Second
			}
		}
		if err == nil {
			backoff = time.Second
			if rep.Uploaded+rep.Fetched+rep.Deleted+len(rep.Conflicts) > 0 {
				log.Info("synced", zap.Int("uploaded", rep.Uploaded), zap.Int("fetched", rep.Fetched),
					zap.Int("deleted", rep.Deleted), zap.Int("conflicts", len(rep.Conflicts)), zap.Int("failed", len(rep.Failed)))
			}
			if w != nil {
				c.watchTree(w, c.Root) // pick up directories the pass created
			}
		}
		t := time.NewTimer(next)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// RecordStatus writes what a pass did to the status file and returns it.
// Conflict copies stay listed for as long as they exist.
func (c *Client) RecordStatus(rep Report, err error) Status {
	prev, _ := ReadStatus(c.Root)
	st := Status{Server: c.API.Base, LastTry: time.Now(), LastSync: prev.LastSync,
		Uploaded: rep.Uploaded, Fetched: rep.Fetched, Deleted: rep.Deleted, Conflicts: rep.Conflicts, Failed: rep.Failed}
	switch {
	case errors.Is(err, ErrOffline):
		st.State, st.Error = "offline", err.Error()
	case err != nil:
		st.State, st.Error = "error", err.Error()
	case len(rep.Failed) > 0:
		st.State, st.LastSync = "error", time.Now()
	default:
		st.State, st.LastSync = "synced", time.Now()
	}
	for _, cp := range prev.Conflicts {
		if !slices.Contains(st.Conflicts, cp) && fileExists(filepath.Join(c.Root, filepath.FromSlash(cp))) {
			st.Conflicts = append(st.Conflicts, cp)
		}
	}
	WriteStatus(c.Root, st)
	return st
}

// watchTree adds a watch on every directory under dir: fsnotify watches one
// directory at a time on Linux and Windows.
func (c *Client) watchTree(w *fsnotify.Watcher, dir string) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if d.Name() == MetaDir {
			return filepath.SkipDir
		}
		_ = w.Add(p)
		return nil
	})
}

func (c *Client) watchLoop(ctx context.Context, w *fsnotify.Watcher, debounce time.Duration, poke func()) {
	meta := filepath.Join(c.Root, MetaDir)
	st := newSettle(debounce, settleMaxFactor*debounce)
	for {
		select {
		case <-ctx.Done():
			st.timer.Stop()
			return
		case <-st.timer.C:
			st.fired()
			poke()
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			if ev.Name == meta || strings.HasPrefix(ev.Name, meta+string(filepath.Separator)) {
				continue
			}
			if ev.Op&fsnotify.Create != 0 {
				c.watchTree(w, ev.Name)
			}
			st.event(time.Now())
		case err, ok := <-w.Errors:
			if !ok {
				return
			}
			c.log().Debug("Client.watchLoop: watcher error, a full pass will catch up", zap.Error(err))
			poke()
		}
	}
}

// settleMaxFactor bounds how long a burst of changes can hold a pass back,
// in debounce periods.
const settleMaxFactor = 5

// settle waits for local changes to settle before a pass, but never longer
// than max after the first change of a burst: a file rewritten every second
// would otherwise keep pushing the pass back for as long as it is written.
type settle struct {
	timer     *time.Timer
	quiet     time.Duration
	max       time.Duration
	first     time.Time
	pending   bool
	deadlined bool
}

func newSettle(quiet, max time.Duration) *settle {
	t := time.NewTimer(time.Hour)
	t.Stop()
	return &settle{timer: t, quiet: quiet, max: max}
}

// event records a change at now and arms the timer.
func (s *settle) event(now time.Time) {
	if !s.pending {
		s.pending, s.first, s.deadlined = true, now, false
		s.timer.Reset(s.quiet)
		return
	}
	if s.deadlined {
		return
	}
	left := s.max - now.Sub(s.first)
	if left <= s.quiet {
		// Close to the cap: fire at the cap, whatever comes next.
		s.deadlined = true
		s.timer.Reset(max(left, 0))
		return
	}
	s.timer.Reset(s.quiet)
}

// fired ends the burst.
func (s *settle) fired() { s.pending = false }

// pollLoop long-polls the server for changes after the client's cursor and
// wakes the main loop when there are any.
func (c *Client) pollLoop(ctx context.Context, poke func()) {
	// seen keeps a pass that leaves the cursor behind (a path that failed)
	// from turning every poll into an immediate answer.
	var seen uint64
	retry := time.Second
	for ctx.Err() == nil {
		_, cur, err := c.State.Position()
		if err != nil {
			return
		}
		ch, err := c.API.Changes(ctx, max(cur, seen), 50*time.Second)
		if err != nil {
			// The gateway is moving or down: retry soon, then less often.
			// A pass also retries on its own backoff.
			select {
			case <-ctx.Done():
				return
			case <-time.After(retry):
			}
			retry = min(retry*2, 15*time.Second)
			continue
		}
		retry = time.Second
		if len(ch.Entries) > 0 {
			seen = ch.Cursor
			poke()
			// Let the pass move the cursor before polling again.
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}
