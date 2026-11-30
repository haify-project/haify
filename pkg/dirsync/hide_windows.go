//go:build windows

package dirsync

import "golang.org/x/sys/windows"

// hideMetaDir marks the reserved directory hidden, as Explorer expects of a
// dot-directory on other systems.
func hideMetaDir(dir string) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return
	}
	_ = windows.SetFileAttributes(p, attrs|windows.FILE_ATTRIBUTE_HIDDEN)
}

// execBitSupported: Windows has no execute bit, so a client there keeps the
// one the server recorded instead of clearing it.
const execBitSupported = false
