package dirsync

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.uber.org/zap"
	"golang.org/x/text/unicode/norm"
)

// Local is one path found in the local directory.
type Local struct {
	// Rel is the path as the local filesystem spells it, OS-separated: it can
	// differ from the synced path in Unicode normalization (macOS).
	Rel     string
	Kind    Kind
	Size    int64
	MtimeNs int64
	Exec    bool
}

// ignoredName reports the files that are each machine's own and never synced:
// Finder and Explorer metadata, and the lock files office suites keep next to
// an open document.
func ignoredName(name string) bool {
	switch name {
	case ".DS_Store", "Thumbs.db", "desktop.ini", "Icon\r", ".localized":
		return true
	}
	return strings.HasPrefix(name, "~$") || strings.HasPrefix(name, ".~lock.") || strings.HasPrefix(name, "._")
}

// Scan walks the local directory. Paths that cannot be synced (names Windows
// cannot hold, symlinks, a second spelling of a name differing only in case)
// are left out and returned in skipped.
func Scan(root string) (map[string]Local, []string, error) {
	out := map[string]Local{}
	fold := map[string]string{}
	var skipped []string
	err := filepath.WalkDir(root, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			if full != root && os.IsPermission(err) {
				skipped = append(skipped, full)
				return filepath.SkipDir
			}
			return err
		}
		if full == root {
			return nil
		}
		name := d.Name()
		if name == MetaDir || ignoredName(name) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, full)
		p := norm.NFC.String(filepath.ToSlash(rel))
		if d.Type()&fs.ModeSymlink != 0 || !d.IsDir() && !d.Type().IsRegular() {
			skipped = append(skipped, p)
			return nil
		}
		if err := ValidatePath(p); err != nil {
			zap.L().Debug("Scan: cannot be synced", zap.String("path", p), zap.Error(err))
			skipped = append(skipped, p)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if other, dup := fold[FoldKey(p)]; dup {
			zap.L().Debug("Scan: differs from another path only in case", zap.String("path", p), zap.String("other", other))
			skipped = append(skipped, p)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		fold[FoldKey(p)] = p
		l := Local{Rel: rel, Kind: KindFile}
		if d.IsDir() {
			l.Kind = KindDir
		} else {
			fi, err := d.Info()
			if err != nil {
				if os.IsNotExist(err) {
					return nil // gone while walking; the next scan sees it
				}
				return err
			}
			l.Size, l.MtimeNs = fi.Size(), fi.ModTime().UnixNano()
			l.Exec = fi.Mode()&0o100 != 0
		}
		out[p] = l
		return nil
	})
	zap.L().Debug("Scan: done", zap.String("root", root), zap.Int("paths", len(out)), zap.Int("skipped", len(skipped)), zap.Error(err))
	return out, skipped, err
}
