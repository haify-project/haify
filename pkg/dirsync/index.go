package dirsync

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	bolt "go.etcd.io/bbolt"
	"go.uber.org/zap"
)

// The server's index lives in one bbolt file on the gateway's state volume.
//
//	entries  path -> Entry (JSON), tombstones included
//	bySeq    big-endian version -> path, the change feed
//	fold     FoldKey(path) -> path, for live paths only
//	meta     "seq", "epoch"
//
// bySeq holds one key per path: a path's old version is deleted when it gets
// a new one, so the feed lists each path once, at its newest version.
var (
	bucketEntries = []byte("entries")
	bucketBySeq   = []byte("bySeq")
	bucketFold    = []byte("fold")
	bucketMeta    = []byte("meta")
	keySeq        = []byte("seq")
	keyEpoch      = []byte("epoch")
)

// ErrCaseCollision is returned when a new path differs from a live one only in
// case or Unicode normalization: macOS and Windows clients could not hold both.
var ErrCaseCollision = errors.New("a path differing only in case already exists")

// Index is the server's record of every path it has seen.
type Index struct {
	db    *bolt.DB
	epoch string
}

// OpenIndex opens or creates the index at file.
func OpenIndex(file string) (*Index, error) {
	log := zap.L()
	start := time.Now()
	db, err := bolt.Open(file, 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		log.Debug("OpenIndex: open failed", zap.String("file", file), zap.Error(err))
		return nil, fmt.Errorf("open sync index %s: %w", file, err)
	}
	ix := &Index{db: db}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bucketEntries, bucketBySeq, bucketFold, bucketMeta} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		meta := tx.Bucket(bucketMeta)
		if e := meta.Get(keyEpoch); e != nil {
			ix.epoch = string(e)
			return nil
		}
		buf := make([]byte, 8)
		if _, err := rand.Read(buf); err != nil {
			return err
		}
		ix.epoch = hex.EncodeToString(buf)
		log.Debug("OpenIndex: new index, new epoch", zap.String("file", file), zap.String("epoch", ix.epoch))
		return meta.Put(keyEpoch, []byte(ix.epoch))
	})
	if err != nil {
		_ = db.Close()
		log.Debug("OpenIndex: initialise failed", zap.String("file", file), zap.Error(err))
		return nil, fmt.Errorf("initialise sync index: %w", err)
	}
	log.Debug("OpenIndex: opened", zap.String("file", file), zap.String("epoch", ix.epoch), zap.Duration("took", time.Since(start)))
	return ix, nil
}

// Close closes the index.
func (ix *Index) Close() error { return ix.db.Close() }

// Epoch identifies this index.
func (ix *Index) Epoch() string { return ix.epoch }

// Cursor is the newest version handed out.
func (ix *Index) Cursor() (uint64, error) {
	var seq uint64
	err := ix.db.View(func(tx *bolt.Tx) error {
		seq = readSeq(tx)
		return nil
	})
	return seq, err
}

// Get returns the entry for p, or nil when the index has never seen it.
func (ix *Index) Get(p string) (*Entry, error) {
	var e *Entry
	err := ix.db.View(func(tx *bolt.Tx) error {
		var err error
		e, err = getEntry(tx, p)
		return err
	})
	return e, err
}

// All calls fn for every entry, tombstones included.
func (ix *Index) All(fn func(Entry) error) error {
	return ix.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketEntries).ForEach(func(_, v []byte) error {
			var e Entry
			if err := json.Unmarshal(v, &e); err != nil {
				return err
			}
			return fn(e)
		})
	})
}

// LiveChildren reports whether any live path sits under dir.
func (ix *Index) LiveChildren(dir string) (bool, error) {
	found := false
	prefix := []byte(dir + "/")
	err := ix.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketEntries).Cursor()
		for k, v := c.Seek(prefix); k != nil && len(k) >= len(prefix) && string(k[:len(prefix)]) == string(prefix); k, v = c.Next() {
			var e Entry
			if err := json.Unmarshal(v, &e); err != nil {
				return err
			}
			if !e.Deleted {
				found = true
				return nil
			}
		}
		return nil
	})
	return found, err
}

// Put records e under the next version and returns it as stored. A new live
// path that collides with another live one on FoldKey is refused.
func (ix *Index) Put(e Entry) (Entry, error) {
	err := ix.db.Update(func(tx *bolt.Tx) error {
		fold := tx.Bucket(bucketFold)
		key := FoldKey(e.Path)
		if !e.Deleted {
			if other := fold.Get([]byte(key)); other != nil && string(other) != e.Path {
				return fmt.Errorf("%w: %s", ErrCaseCollision, other)
			}
		}
		old, err := getEntry(tx, e.Path)
		if err != nil {
			return err
		}
		seq := readSeq(tx) + 1
		if err := tx.Bucket(bucketMeta).Put(keySeq, seqKey(seq)); err != nil {
			return err
		}
		bySeq := tx.Bucket(bucketBySeq)
		if old != nil {
			if err := bySeq.Delete(seqKey(old.Version)); err != nil {
				return err
			}
		}
		e.Version = seq
		if err := bySeq.Put(seqKey(seq), []byte(e.Path)); err != nil {
			return err
		}
		if e.Deleted {
			if err := fold.Delete([]byte(key)); err != nil {
				return err
			}
		} else if err := fold.Put([]byte(key), []byte(e.Path)); err != nil {
			return err
		}
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketEntries).Put([]byte(e.Path), raw)
	})
	if err != nil {
		zap.L().Debug("Index.Put: refused", zap.String("path", e.Path), zap.Bool("deleted", e.Deleted), zap.Error(err))
		return Entry{}, err
	}
	zap.L().Debug("Index.Put: recorded", zap.String("path", e.Path), zap.String("kind", string(e.Kind)),
		zap.Uint64("version", e.Version), zap.Bool("deleted", e.Deleted))
	return e, nil
}

// Changes lists the entries changed after since, oldest first, at most limit.
func (ix *Index) Changes(since uint64, limit int) (Changes, error) {
	out := Changes{Epoch: ix.epoch, Cursor: since}
	err := ix.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketBySeq).Cursor()
		entries := tx.Bucket(bucketEntries)
		for k, v := c.Seek(seqKey(since + 1)); k != nil; k, v = c.Next() {
			if len(out.Entries) >= limit {
				out.More = true
				return nil
			}
			raw := entries.Get(v)
			if raw == nil {
				continue
			}
			var e Entry
			if err := json.Unmarshal(raw, &e); err != nil {
				return err
			}
			out.Entries = append(out.Entries, e)
			out.Cursor = binary.BigEndian.Uint64(k)
		}
		if !out.More {
			out.Cursor = readSeq(tx)
		}
		return nil
	})
	return out, err
}

func getEntry(tx *bolt.Tx, p string) (*Entry, error) {
	raw := tx.Bucket(bucketEntries).Get([]byte(p))
	if raw == nil {
		return nil, nil
	}
	var e Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, fmt.Errorf("decode index entry %s: %w", p, err)
	}
	return &e, nil
}

func readSeq(tx *bolt.Tx) uint64 {
	v := tx.Bucket(bucketMeta).Get(keySeq)
	if len(v) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(v)
}

func seqKey(n uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, n)
	return b
}
