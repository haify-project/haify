package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/haify-project/haify/pkg/dirsync"
)

// serviceID names the background service of one directory: its base name,
// for a person reading a service list, and a hash of its full path, so two
// directories of the same name do not collide.
func serviceID(dir string) string {
	sum := sha256.Sum256([]byte(dir))
	var b strings.Builder
	for _, r := range strings.ToLower(filepath.Base(dir)) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			b.WriteRune(r)
		}
	}
	name := b.String()
	if len(name) > 24 {
		name = name[:24]
	}
	if name == "" {
		name = "dir"
	}
	return "haify-sync-" + name + "-" + hex.EncodeToString(sum[:4])
}

func cmdInstall(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	dir, err := dirArg(pos)
	if err != nil {
		return err
	}
	if _, err := dirsync.LoadConfig(dir); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	where, err := installService(serviceID(dir), exe, dir)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "%s now syncs in the background (%s).\n", dir, where)
	return nil
}

func cmdUninstall(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	dir, err := dirArg(pos)
	if err != nil {
		return err
	}
	if err := uninstallService(serviceID(dir)); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Background sync of %s stopped and removed; the files stay where they are.\n", dir)
	return nil
}

func serviceState(dir string) string { return queryService(serviceID(dir)) }
