package dirsync

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"go.uber.org/zap"
)

// Client keeps one local directory in sync with a gateway.
type Client struct {
	Root  string
	API   *API
	State *State
	// Host names this machine in conflict copies.
	Host string
	Log  *zap.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Report is what one pass did.
type Report struct {
	Uploaded, Fetched, Deleted int
	Conflicts                  []string
	Failed                     []string
	Skipped                    []string
	// Cursor is the server version the pass caught up to.
	Cursor uint64
}

// ErrOffline wraps every failure to reach the gateway: the pass stopped and
// nothing is lost, the next one picks up from the same place.
var ErrOffline = errors.New("sync gateway unreachable")

type action int

const (
	actNone action = iota
	actAdopt
	actFetch
	actRemoveLocal
	actPush
	actDeleteRemote
	actConflict
	actForget
)

func (a action) String() string {
	return [...]string{"none", "adopt", "fetch", "remove-local", "push", "delete-remote", "conflict", "forget"}[a]
}

// item is one path of a pass and what to do with it.
type item struct {
	path   string
	act    action
	rec    *Record
	local  *Local
	remote *Entry
	hash   string // local content hash, when it was computed
}

func (c *Client) log() *zap.Logger {
	if c.Log != nil {
		return c.Log
	}
	return zap.L()
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// SyncOnce runs one pass: fetch what changed on the server since the last
// pass, scan the local directory, and bring the two together.
func (c *Client) SyncOnce(ctx context.Context) (Report, error) {
	log := c.log()
	start := time.Now()
	var rep Report
	info, err := c.API.Info(ctx)
	if err != nil {
		return rep, offline(err)
	}
	epoch, cursor, err := c.State.Position()
	if err != nil {
		return rep, err
	}
	if epoch != info.Epoch {
		if epoch != "" {
			log.Warn("the sync gateway's index was rebuilt; matching every path by content", zap.String("old_epoch", epoch),
				zap.String("new_epoch", info.Epoch))
		}
		if err := c.State.ResetVersions(); err != nil {
			return rep, err
		}
		cursor = 0
	}
	remote, next, err := c.pull(ctx, info.Epoch, cursor)
	if err != nil {
		return rep, err
	}
	recs, err := c.State.Records()
	if err != nil {
		return rep, err
	}
	local, skipped, err := Scan(c.Root)
	if err != nil {
		return rep, fmt.Errorf("scan %s: %w", c.Root, err)
	}
	rep.Skipped = skipped
	items, err := c.plan(recs, local, remote)
	if err != nil {
		return rep, err
	}
	log.Debug("Client.SyncOnce: planned", zap.Int("remote_changes", len(remote)), zap.Int("local_paths", len(local)),
		zap.Int("records", len(recs)), zap.Int("items", len(items)))
	if err := c.execute(ctx, items, &rep); err != nil {
		return rep, err
	}
	rep.Cursor = cursor
	if len(rep.Failed) == 0 {
		if err := c.State.SetPosition(info.Epoch, next); err != nil {
			return rep, err
		}
		rep.Cursor = next
	}
	c.purgeTrash()
	log.Debug("Client.SyncOnce: done", zap.Int("uploaded", rep.Uploaded), zap.Int("fetched", rep.Fetched),
		zap.Int("deleted", rep.Deleted), zap.Int("conflicts", len(rep.Conflicts)), zap.Int("failed", len(rep.Failed)),
		zap.Uint64("cursor", rep.Cursor), zap.Duration("took", time.Since(start)))
	return rep, nil
}

// pull reads every change after cursor, keeping the newest entry per path.
func (c *Client) pull(ctx context.Context, epoch string, cursor uint64) (map[string]Entry, uint64, error) {
	remote := map[string]Entry{}
	next := cursor
	for {
		ch, err := c.API.Changes(ctx, next, 0)
		if err != nil {
			return nil, 0, offline(err)
		}
		if ch.Epoch != epoch {
			return nil, 0, fmt.Errorf("%w: the gateway's index changed during the pass", ErrOffline)
		}
		for _, e := range ch.Entries {
			remote[e.Path] = e
		}
		next = ch.Cursor
		if !ch.More {
			return remote, next, nil
		}
	}
}

// plan decides, per path that may have changed on either side, what to do.
func (c *Client) plan(recs map[string]Record, local map[string]Local, remote map[string]Entry) ([]*item, error) {
	cand := map[string]bool{}
	for p := range remote {
		cand[p] = true
	}
	for p, l := range local {
		if r, ok := recs[p]; !ok || !sameStat(r, l) {
			cand[p] = true
		}
	}
	for p := range recs {
		if _, ok := local[p]; !ok {
			cand[p] = true
		}
	}
	var items []*item
	for p := range cand {
		it := &item{path: p}
		if r, ok := recs[p]; ok {
			it.rec = &r
		}
		if l, ok := local[p]; ok {
			it.local = &l
		}
		if e, ok := remote[p]; ok {
			it.remote = &e
		}
		if ignoredName(baseName(p)) {
			continue
		}
		if err := c.decide(it); err != nil {
			c.log().Warn("sync: cannot read local file", zap.String("path", p), zap.Error(err))
			continue
		}
		if it.act != actNone {
			items = append(items, it)
		}
	}
	return items, nil
}

func sameStat(r Record, l Local) bool {
	if r.Kind != l.Kind {
		return false
	}
	if l.Kind == KindDir {
		return true
	}
	return r.Size == l.Size && r.MtimeNs == l.MtimeNs && (!execBitSupported || r.Exec == l.Exec)
}

// decide sets it.act from what changed on each side since the record.
func (c *Client) decide(it *item) error {
	lc, err := c.localChanged(it)
	if err != nil {
		return err
	}
	rec, l, r := it.rec, it.local, it.remote
	rc := r != nil && (rec == nil && !r.Deleted || rec != nil && r.Version != rec.Version)
	switch {
	case !lc && !rc:
		it.act = actNone
	case !lc && rc:
		switch {
		case r.Deleted && l == nil:
			it.act = actForget
		case r.Deleted:
			it.act = actRemoveLocal
		case c.sameContent(it):
			it.act = actAdopt
		default:
			it.act = actFetch
		}
	case lc && !rc:
		switch {
		case l == nil && rec == nil:
			it.act = actNone
		case l == nil:
			it.act = actDeleteRemote
		default:
			it.act = actPush
		}
	default: // changed on both sides
		switch {
		case l == nil && r.Deleted:
			it.act = actForget
		case r.Deleted:
			it.act = actPush // an edit beats a delete
		case l == nil:
			it.act = actFetch
		case c.sameContent(it):
			it.act = actAdopt
		default:
			it.act = actConflict
		}
	}
	c.log().Debug("Client.decide", zap.String("path", it.path), zap.Bool("local_changed", lc), zap.Bool("remote_changed", rc),
		zap.String("action", it.act.String()))
	return nil
}

// localChanged compares the local path with its record, hashing a file only
// when its size or time moved. A file that was only touched gets its record's
// time updated and counts as unchanged.
func (c *Client) localChanged(it *item) (bool, error) {
	rec, l := it.rec, it.local
	switch {
	case rec == nil:
		return l != nil, nil
	case l == nil:
		return true, nil
	case l.Kind != rec.Kind:
		return true, nil
	case l.Kind == KindDir || sameStat(*rec, *l):
		return false, nil
	}
	h, err := hashFile(c.localPath(it.path, l))
	if err != nil {
		return false, err
	}
	it.hash = h
	if h == rec.Hash && (!execBitSupported || l.Exec == rec.Exec) {
		touched := *rec
		touched.Size, touched.MtimeNs = l.Size, l.MtimeNs
		it.rec = &touched
		return false, c.State.Put(it.path, touched)
	}
	return true, nil
}

// sameContent: local and remote hold the same thing, so only the record is
// missing (a first join over a copy, or a rebuilt server index).
func (c *Client) sameContent(it *item) bool {
	l, r := it.local, it.remote
	if l == nil || r == nil || r.Deleted || l.Kind != r.Kind {
		return false
	}
	if l.Kind == KindDir {
		return true
	}
	if l.Size != r.Size {
		return false
	}
	if it.hash == "" {
		h, err := hashFile(c.localPath(it.path, l))
		if err != nil {
			return false
		}
		it.hash = h
	}
	return it.hash == r.Hash
}

// execute runs the plan in three phases: local removals the server asked for,
// children first, so a name freed on a case-insensitive disk can be reused;
// then fetches, uploads and conflicts, parents first; then deletions on the
// server, children first.
func (c *Client) execute(ctx context.Context, items []*item, rep *Report) error {
	byPath := func(a, b *item) int {
		switch {
		case a.path < b.path:
			return -1
		case a.path > b.path:
			return 1
		}
		return 0
	}
	slices.SortFunc(items, byPath)
	var removes, middle, deletes []*item
	for _, it := range items {
		switch it.act {
		case actRemoveLocal:
			removes = append(removes, it)
		case actDeleteRemote:
			deletes = append(deletes, it)
		default:
			middle = append(middle, it)
		}
	}
	slices.Reverse(removes)
	slices.Reverse(deletes)
	for _, phase := range [][]*item{removes, middle, deletes} {
		for _, it := range phase {
			if err := ctx.Err(); err != nil {
				return offline(err)
			}
			if err := c.apply(ctx, it, rep); err != nil {
				if isOffline(err) {
					return offline(err)
				}
				c.log().Warn("sync: path not synced this pass", zap.String("path", it.path),
					zap.String("action", it.act.String()), zap.Error(err))
				rep.Failed = append(rep.Failed, it.path)
			}
		}
	}
	return nil
}

func offline(err error) error {
	if errors.Is(err, ErrOffline) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrOffline, err)
}

func isOffline(err error) bool {
	var ue *url.Error
	return errors.Is(err, ErrOffline) || errors.As(err, &ue) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

func baseName(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[i+1:]
		}
	}
	return p
}
