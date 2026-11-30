package dirsync

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
	"go.uber.org/zap"
)

// Record is what a client last agreed with the server on, per path.
type Record struct {
	Kind    Kind   `json:"kind"`
	Version uint64 `json:"version"`
	Hash    string `json:"hash,omitempty"`
	Size    int64  `json:"size,omitempty"`
	// MtimeNs is the local file's modification time when it was last
	// synced; a file whose size and time still match is not rehashed.
	MtimeNs int64 `json:"mtime_ns,omitempty"`
	Exec    bool  `json:"exec,omitempty"`
}

// Config is how a local directory reaches its gateway.
type Config struct {
	Server      string `json:"server"`
	Token       string `json:"token"`
	Fingerprint string `json:"fingerprint"`
	// Host names this machine in conflict copies.
	Host string `json:"host"`
}

// State is a client's state, in <dir>/.haify-sync/state.db.
type State struct {
	db *bolt.DB
}

var (
	bucketRecords = []byte("records")
	bucketCMeta   = []byte("meta")
	keyCursor     = []byte("cursor")
	keyCEpoch     = []byte("epoch")
)

// MetaPath is a file under a local directory's reserved directory.
func MetaPath(root string, name ...string) string {
	return filepath.Join(append([]string{root, MetaDir}, name...)...)
}

// OpenState opens the state of the directory root.
func OpenState(root string) (*State, error) {
	if err := os.MkdirAll(MetaPath(root), 0o700); err != nil {
		return nil, err
	}
	hideMetaDir(MetaPath(root))
	db, err := bolt.Open(MetaPath(root, "state.db"), 0o600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("open sync state (is another haify-sync running on %s?): %w", root, err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bucketRecords, bucketCMeta} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &State{db: db}, nil
}

// Close closes the state.
func (s *State) Close() error { return s.db.Close() }

// Position is the server epoch and cursor the client has caught up to.
func (s *State) Position() (string, uint64, error) {
	var epoch string
	var cur uint64
	err := s.db.View(func(tx *bolt.Tx) error {
		m := tx.Bucket(bucketCMeta)
		epoch = string(m.Get(keyCEpoch))
		if v := m.Get(keyCursor); len(v) == 8 {
			cur = beUint64(v)
		}
		return nil
	})
	return epoch, cur, err
}

// SetPosition records the epoch and cursor.
func (s *State) SetPosition(epoch string, cursor uint64) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		m := tx.Bucket(bucketCMeta)
		if err := m.Put(keyCEpoch, []byte(epoch)); err != nil {
			return err
		}
		return m.Put(keyCursor, seqKey(cursor))
	})
}

// ResetVersions forgets every version, keeping hashes, for a server whose
// index was rebuilt: paths are then matched by content.
func (s *State) ResetVersions() error {
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRecords)
		return b.ForEach(func(k, v []byte) error {
			var r Record
			if err := json.Unmarshal(v, &r); err != nil {
				return err
			}
			r.Version = 0
			raw, _ := json.Marshal(r)
			return b.Put(k, raw)
		})
	})
}

// Records loads every record.
func (s *State) Records() (map[string]Record, error) {
	out := map[string]Record{}
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketRecords).ForEach(func(k, v []byte) error {
			var r Record
			if err := json.Unmarshal(v, &r); err != nil {
				return err
			}
			out[string(k)] = r
			return nil
		})
	})
	return out, err
}

// Put stores a record.
func (s *State) Put(p string, r Record) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	zap.L().Debug("State.Put: record", zap.String("path", p), zap.Uint64("version", r.Version), zap.String("kind", string(r.Kind)))
	return s.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(bucketRecords).Put([]byte(p), raw) })
}

// Delete forgets a path.
func (s *State) Delete(p string) error {
	zap.L().Debug("State.Delete: record", zap.String("path", p))
	return s.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(bucketRecords).Delete([]byte(p)) })
}

// LoadConfig reads <dir>/.haify-sync/config.json.
func LoadConfig(root string) (Config, error) {
	var c Config
	raw, err := os.ReadFile(MetaPath(root, "config.json"))
	if err != nil {
		return c, fmt.Errorf("%s is not joined to a sync gateway (run haify-sync join): %w", root, err)
	}
	err = json.Unmarshal(raw, &c)
	return c, err
}

// SaveConfig writes the config, readable by the owner only: it holds the token.
func SaveConfig(root string, c Config) error {
	if err := os.MkdirAll(MetaPath(root), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileSync(MetaPath(root, "config.json"), raw, 0o600)
}

// Status is what the client last did, in <dir>/.haify-sync/status.json.
type Status struct {
	State     string    `json:"state"` // synced, syncing, offline, error
	Server    string    `json:"server"`
	LastSync  time.Time `json:"last_sync,omitzero"`
	LastTry   time.Time `json:"last_try"`
	Error     string    `json:"error,omitempty"`
	Uploaded  int       `json:"uploaded"`
	Fetched   int       `json:"fetched"`
	Deleted   int       `json:"deleted"`
	Conflicts []string  `json:"conflicts,omitempty"`
	Failed    []string  `json:"failed,omitempty"`
}

// WriteStatus records the status for `haify-sync status`.
func WriteStatus(root string, st Status) {
	raw, _ := json.MarshalIndent(st, "", "  ")
	_ = writeFileSync(MetaPath(root, "status.json"), raw, 0o600)
}

// ReadStatus reads the last status.
func ReadStatus(root string) (Status, error) {
	var st Status
	raw, err := os.ReadFile(MetaPath(root, "status.json"))
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(raw, &st)
	return st, err
}

func beUint64(b []byte) uint64 {
	var n uint64
	for _, c := range b {
		n = n<<8 | uint64(c)
	}
	return n
}
