package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/haify-project/haify/pkg/dirsync"
	"go.uber.org/zap"
)

func cmdJoin(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	server := fs.String("server", "", "the gateway, https://<service-ip>:3378")
	token := fs.String("token", "", "this machine's token (haify gateway sync token add); or HAIFY_SYNC_TOKEN")
	fp := fs.String("fingerprint", "", "the gateway certificate's fingerprint, sha256:...; without it the one presented now is pinned")
	host := fs.String("name", "", "this machine's name in conflict copies (default: the host name)")
	debug := fs.Bool("debug", false, "trace every step")
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	dir, err := dirArg(pos)
	if err != nil {
		return err
	}
	setupLog(*debug, false)
	if *token == "" {
		*token = os.Getenv("HAIFY_SYNC_TOKEN")
	}
	if *server == "" || *token == "" {
		return errors.New("join needs --server and --token")
	}
	if !strings.Contains(*server, "://") {
		*server = "https://" + *server
	}
	if !strings.Contains(strings.SplitN(*server, "://", 2)[1], ":") {
		*server = fmt.Sprintf("%s:%d", strings.TrimRight(*server, "/"), dirsync.DefaultPort)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if *fp == "" {
		got, err := dirsync.FetchFingerprint(ctx, *server)
		if err != nil {
			return fmt.Errorf("reach %s: %w", *server, err)
		}
		_, _ = fmt.Fprintf(out, "Pinned the gateway certificate %s\n(compare it with the one `haify gateway sync get` shows)\n", got)
		*fp = got
	}
	if *host == "" {
		*host, _ = os.Hostname()
	}
	api := &dirsync.API{Base: *server, Token: *token, HTTP: dirsync.PinnedClient(*fp)}
	info, err := api.Info(ctx)
	if err != nil {
		return fmt.Errorf("check the gateway: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	cfg := dirsync.Config{Server: *server, Token: *token, Fingerprint: strings.ToLower(*fp), Host: *host}
	if err := dirsync.SaveConfig(dir, cfg); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "%s is joined to %s (%d changes on the gateway).\n"+
		"Files already in it are merged: the same content is matched, different content is kept as a conflict copy.\n"+
		"Next: haify-sync install %q (or haify-sync run %q)\n", dir, *server, info.Cursor, dir, dir)
	return nil
}

// openClient loads a joined directory.
func openClient(dir string, log *zap.Logger) (*dirsync.Client, func(), error) {
	cfg, err := dirsync.LoadConfig(dir)
	if err != nil {
		return nil, nil, err
	}
	st, err := dirsync.OpenState(dir)
	if err != nil {
		return nil, nil, err
	}
	c := &dirsync.Client{
		Root:  dir,
		API:   &dirsync.API{Base: cfg.Server, Token: cfg.Token, HTTP: dirsync.PinnedClient(cfg.Fingerprint)},
		State: st,
		Host:  cfg.Host,
		Log:   log,
	}
	return c, func() { _ = st.Close() }, nil
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	once := fs.Bool("once", false, "one pass, then exit")
	service := fs.Bool("service", false, "log as JSON (set by install)")
	debug := fs.Bool("debug", false, "trace every step")
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	dir, err := dirArg(pos)
	if err != nil {
		return err
	}
	if isWindowsService() {
		return runWindowsService(dir, *debug)
	}
	log := setupLog(*debug, *service)
	defer func() { _ = log.Sync() }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return syncDir(ctx, dir, *once, log)
}

// syncDir runs the client on dir until ctx ends.
func syncDir(ctx context.Context, dir string, once bool, log *zap.Logger) error {
	c, closeFn, err := openClient(dir, log)
	if err != nil {
		return err
	}
	defer closeFn()
	if once {
		rep, err := c.SyncOnce(ctx)
		c.RecordStatus(rep, err)
		if err != nil {
			return err
		}
		log.Info("synced", zap.Int("uploaded", rep.Uploaded), zap.Int("fetched", rep.Fetched),
			zap.Int("deleted", rep.Deleted), zap.Strings("conflicts", rep.Conflicts), zap.Strings("failed", rep.Failed),
			zap.Strings("skipped", rep.Skipped))
		if len(rep.Failed) > 0 {
			return fmt.Errorf("%d paths not synced", len(rep.Failed))
		}
		return nil
	}
	log.Info("syncing", zap.String("dir", dir), zap.String("server", c.API.Base))
	return c.Run(ctx, dirsync.RunOptions{})
}

func cmdStatus(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	dir, err := dirArg(pos)
	if err != nil {
		return err
	}
	cfg, err := dirsync.LoadConfig(dir)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Directory: %s\nGateway:   %s\n", dir, cfg.Server)
	st, err := dirsync.ReadStatus(dir)
	if err != nil {
		_, _ = fmt.Fprintln(out, "State:     not synced yet")
		return nil
	}
	_, _ = fmt.Fprintf(out, "State:     %s\n", st.State)
	if !st.LastSync.IsZero() {
		_, _ = fmt.Fprintf(out, "Last sync: %s (%s ago)\n", st.LastSync.Format(time.DateTime), time.Since(st.LastSync).Round(time.Second))
	}
	if st.Error != "" {
		_, _ = fmt.Fprintf(out, "Error:     %s\n", st.Error)
	}
	for _, p := range st.Conflicts {
		_, _ = fmt.Fprintf(out, "Conflict:  %s\n", p)
	}
	for _, p := range st.Failed {
		_, _ = fmt.Fprintf(out, "Not synced: %s\n", p)
	}
	_, _ = fmt.Fprintf(out, "Service:   %s\n", serviceState(dir))
	return nil
}
