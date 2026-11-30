// Command haify-sync keeps a directory on a Mac, Windows or Linux machine as
// a full local replica of a Haify sync gateway's directory, and runs that
// gateway's server on the storage nodes.
//
//	haify-sync join <dir> --server https://<service-ip>:3378 --token <token>
//	haify-sync run <dir>          sync in the foreground
//	haify-sync install <dir>      sync in the background, from login/boot
//	haify-sync uninstall <dir>
//	haify-sync status <dir>
//	haify-sync serve ...          the gateway side (started by its systemd unit)
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/haify-project/haify/pkg/dirsync"
	"github.com/haify-project/haify/pkg/logging"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const usage = `usage: haify-sync <command> [flags]

Client commands (macOS, Windows, Linux):
  join <dir>       pair a local directory with a sync gateway
  run <dir>        keep it in sync in the foreground
  install <dir>    keep it in sync in the background (launchd, systemd --user, Windows service)
  uninstall <dir>  stop the background sync
  status <dir>     show the last sync

Gateway command (storage nodes):
  serve            serve a gateway directory (run by haify-syncd@<resource>.service)
  cert             create the gateway certificate if missing and print its fingerprint

Add --debug to any command for a trace.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "serve":
		err = cmdServe(args[1:])
	case "cert":
		err = cmdCert(args[1:], stdout)
	case "join":
		err = cmdJoin(args[1:], stdout)
	case "run":
		err = cmdRun(args[1:])
	case "install":
		err = cmdInstall(args[1:], stdout)
	case "uninstall":
		err = cmdUninstall(args[1:], stdout)
	case "status":
		err = cmdStatus(args[1:], stdout)
	case "-h", "--help", "help":
		_, _ = fmt.Fprint(stdout, usage)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		_, _ = fmt.Fprintln(stderr, "haify-sync:", err)
		return 1
	}
	return 0
}

// flags parses a subcommand's flags, which may come before or after its one
// positional argument.
func flags(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func setupLog(debug, service bool) *zap.Logger {
	level := logging.ParseLevel(os.Getenv(logging.EnvLevel), zapcore.InfoLevel)
	if debug {
		level = zapcore.DebugLevel
	}
	if service {
		if debug {
			_ = os.Setenv(logging.EnvLevel, "debug")
		}
		return logging.Production()
	}
	return logging.Console(level)
}

// dirArg resolves the one directory argument to an absolute path.
func dirArg(pos []string) (string, error) {
	if len(pos) != 1 {
		return "", errors.New("give exactly one directory")
	}
	return filepath.Abs(pos[0])
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	root := fs.String("root", "", "the synced directory (the gateway's data volume)")
	state := fs.String("state", "", "where the index, tokens and certificate live (the gateway's state volume)")
	listen := fs.String("listen", fmt.Sprintf(":%d", dirsync.DefaultPort), "address to listen on (the service IP)")
	debug := fs.Bool("debug", false, "trace every step")
	if _, err := flags(fs, args); err != nil {
		return err
	}
	if *root == "" || *state == "" {
		return errors.New("serve needs --root and --state")
	}
	log := setupLog(*debug, true)
	defer func() { _ = log.Sync() }()
	if err := os.MkdirAll(*state, 0o700); err != nil {
		return err
	}
	ix, err := dirsync.OpenIndex(filepath.Join(*state, "index.db"))
	if err != nil {
		return err
	}
	defer func() { _ = ix.Close() }()
	var ips []net.IP
	if host, _, err := net.SplitHostPort(*listen); err == nil && net.ParseIP(host) != nil {
		ips = append(ips, net.ParseIP(host))
	}
	cert, err := dirsync.EnsureCert(filepath.Join(*state, "tls.crt"), filepath.Join(*state, "tls.key"), ips)
	if err != nil {
		return fmt.Errorf("server certificate: %w", err)
	}
	srv := &dirsync.Server{Root: *root, Index: ix, Tokens: &dirsync.TokenStore{File: filepath.Join(*state, "tokens")}, Log: log}
	if err := srv.Rescan(); err != nil {
		return err
	}
	hs := &http.Server{
		Addr:              *listen,
		Handler:           srv.Handler(),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		log.Info("sync gateway stopping")
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	log.Info("sync gateway serving", zap.String("listen", *listen), zap.String("root", *root),
		zap.String("fingerprint", dirsync.Fingerprint(cert.Certificate[0])))
	if err := hs.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func cmdCert(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("cert", flag.ContinueOnError)
	state := fs.String("state", "", "the gateway's state directory")
	ip := fs.String("ip", "", "the service IP, put in a new certificate")
	if _, err := flags(fs, args); err != nil {
		return err
	}
	if *state == "" {
		return errors.New("cert needs --state")
	}
	var ips []net.IP
	if p := net.ParseIP(*ip); p != nil {
		ips = append(ips, p)
	}
	cert, err := dirsync.EnsureCert(filepath.Join(*state, "tls.crt"), filepath.Join(*state, "tls.key"), ips)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, dirsync.Fingerprint(cert.Certificate[0]))
	return err
}
