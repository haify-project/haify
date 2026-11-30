// Package dirsync keeps a directory on a Mac, Windows or Linux machine as a
// full local replica of a directory on a Haify sync gateway.
//
// The gateway side (Server) owns one directory on the gateway's data volume
// and an index of it on the state volume, both DRBD-replicated, so a node
// failure moves the server with its data to the next node and clients only
// reconnect. The client side (Client) keeps a complete copy of the directory
// on the local disk: it is read and written there at local speed, keeps
// working while the cluster is unreachable, and exchanges what changed on
// either side when it can reach the gateway again.
//
// Every change on the server gets the next number of one sequence, its
// version. A client remembers, per path, the version it last agreed with the
// server on, and sends it with every upload and delete; the server refuses a
// change made against an older version than the one it holds (HTTP 409). A
// refused upload is a conflict: the client keeps both by uploading its copy
// under a conflict name and taking the server's copy under the original one.
// No write on either side is ever silently lost.
package dirsync

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Kind is what a path is.
type Kind string

const (
	// KindFile is a regular file.
	KindFile Kind = "file"
	// KindDir is a directory.
	KindDir Kind = "dir"
)

// Entry is the server's record of one path.
type Entry struct {
	Path string `json:"path"`
	Kind Kind   `json:"kind"`
	// Version is the sequence number of the last change to the path.
	Version uint64 `json:"version"`
	// Hash is the hex SHA-256 of the content; empty for directories.
	Hash string `json:"hash,omitempty"`
	Size int64  `json:"size,omitempty"`
	// MtimeNs is the modification time the uploading client reported.
	MtimeNs int64 `json:"mtime_ns,omitempty"`
	// Exec is set for files with an execute bit on a Unix client.
	Exec bool `json:"exec,omitempty"`
	// Deleted marks a tombstone: the path existed and was deleted at Version.
	Deleted bool `json:"deleted,omitempty"`
}

// Info is the server's answer to GET /v1/info.
type Info struct {
	// Epoch identifies the server's index. It changes only when the index is
	// rebuilt from nothing; a client that sees a new epoch forgets its cursor.
	Epoch string `json:"epoch"`
	// Cursor is the newest version the server has handed out.
	Cursor uint64 `json:"cursor"`
}

// Changes is the server's answer to GET /v1/changes.
type Changes struct {
	Epoch   string  `json:"epoch"`
	Entries []Entry `json:"entries"`
	// Cursor is the version to ask from next time.
	Cursor uint64 `json:"cursor"`
	// More is set when the server stopped at the page limit.
	More bool `json:"more,omitempty"`
}

// HTTP headers that carry file metadata on GET and PUT.
const (
	HeaderVersion = "X-Haify-Version"
	HeaderHash    = "X-Haify-Hash"
	HeaderMtime   = "X-Haify-Mtime"
	HeaderExec    = "X-Haify-Exec"
	HeaderKind    = "X-Haify-Kind"
)

// MetaDir is the name reserved on both sides for dirsync's own files: the
// client's state and trash in the local directory, the server's temporary
// uploads in the shared one. No synced path may contain it.
const MetaDir = ".haify-sync"

// DefaultPort is where the sync gateway listens.
const DefaultPort = 3378

// windowsReserved are names Windows will not create in any directory, with or
// without an extension.
var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// ErrInvalidPath is wrapped by every path rejection.
var ErrInvalidPath = errors.New("invalid path")

// ValidatePath checks a synced path: relative, slash-separated, NFC, and a
// name every client platform can create. The server enforces it, so a path
// that exists on the server can be materialized on a Mac, a Windows machine
// and a Linux machine alike.
func ValidatePath(p string) error {
	if p == "" {
		return fmt.Errorf("%w: empty", ErrInvalidPath)
	}
	if !utf8.ValidString(p) {
		return fmt.Errorf("%w: %q is not UTF-8", ErrInvalidPath, p)
	}
	if !norm.NFC.IsNormalString(p) {
		return fmt.Errorf("%w: %q is not in Unicode NFC", ErrInvalidPath, p)
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return fmt.Errorf("%w: %q must be relative and use /", ErrInvalidPath, p)
	}
	if path.Clean(p) != p {
		return fmt.Errorf("%w: %q is not clean", ErrInvalidPath, p)
	}
	for name := range strings.SplitSeq(p, "/") {
		if err := validateName(name); err != nil {
			return fmt.Errorf("%w: %q: %v", ErrInvalidPath, p, err)
		}
	}
	return nil
}

func validateName(name string) error {
	switch {
	case name == "" || name == "." || name == "..":
		return fmt.Errorf("name %q", name)
	case strings.EqualFold(name, MetaDir):
		return fmt.Errorf("%s is reserved", MetaDir)
	case len(name) > 255:
		return errors.New("name longer than 255 bytes")
	case strings.HasSuffix(name, ".") || strings.HasSuffix(name, " "):
		return errors.New("name ends in a dot or a space (Windows cannot create it)")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"|?*`, r) {
			return fmt.Errorf("name has %q (Windows cannot create it)", r)
		}
	}
	base := strings.ToUpper(name)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	if windowsReserved[strings.TrimRightFunc(base, unicode.IsSpace)] {
		return fmt.Errorf("%s is a reserved name on Windows", name)
	}
	return nil
}

// FoldKey is the key two paths collide on when a case-insensitive filesystem
// (the default on macOS and Windows) holds them: case-folded NFC.
func FoldKey(p string) string {
	return strings.ToLower(norm.NFC.String(p))
}

// Parent is the directory holding p, or "" at the top.
func Parent(p string) string {
	d := path.Dir(p)
	if d == "." {
		return ""
	}
	return d
}

// ConflictName is where a client puts its own copy of a path it changed at
// the same time as someone else: "report (conflict mac-1 2026-11-30 1504).txt".
func ConflictName(p, host string, at time.Time) string {
	dir, file := path.Split(p)
	ext := path.Ext(file)
	if ext == file { // ".bashrc": the whole name is the extension
		ext = ""
	}
	stem := strings.TrimSuffix(file, ext)
	host = sanitizeHost(host)
	return dir + fmt.Sprintf("%s (conflict %s %s)%s", stem, host, at.Format("2006-01-02 150405"), ext)
}

// sanitizeHost keeps a host name usable inside a file name on every platform.
func sanitizeHost(h string) string {
	var b strings.Builder
	for _, r := range h {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			continue
		}
		b.WriteRune(r)
	}
	s := strings.Trim(b.String(), ". ")
	if s == "" {
		return "client"
	}
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}
