//go:build !windows

package dirsync

// hideMetaDir: the leading dot already hides it on macOS and Linux.
func hideMetaDir(string) {}

// execBitSupported: the execute bit is synced from macOS and Linux.
const execBitSupported = true
