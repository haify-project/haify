package main

import (
	"context"
	"fmt"
	"time"

	"github.com/haify-project/haify/pkg/dirsync"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// A Windows service, started at boot. Installing one needs an administrator
// prompt; the service runs as LocalSystem and logs to
// <dir>\.haify-sync\haify-sync.log.
func installService(id, exe, dir string) (string, error) {
	m, err := mgr.Connect()
	if err != nil {
		return "", fmt.Errorf("open the service manager (run as administrator): %w", err)
	}
	defer func() { _ = m.Disconnect() }()
	if s, err := m.OpenService(id); err == nil {
		_ = s.Close()
		return "", fmt.Errorf("service %s already exists (haify-sync uninstall first)", id)
	}
	s, err := m.CreateService(id, exe, mgr.Config{
		DisplayName: "Haify Sync " + dir,
		Description: "Keeps " + dir + " in sync with a Haify sync gateway",
		StartType:   mgr.StartAutomatic,
	}, "run", dir, "--service")
	if err != nil {
		return "", err
	}
	defer func() { _ = s.Close() }()
	_ = s.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: 5 * time.Second}}, 86400)
	if err := s.Start(); err != nil {
		return "", fmt.Errorf("start service %s: %w", id, err)
	}
	return "Windows service " + id + ", log " + dirsync.MetaPath(dir, "haify-sync.log"), nil
}

func uninstallService(id string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("open the service manager (run as administrator): %w", err)
	}
	defer func() { _ = m.Disconnect() }()
	s, err := m.OpenService(id)
	if err != nil {
		return nil
	}
	defer func() { _ = s.Close() }()
	_, _ = s.Control(svc.Stop)
	return s.Delete()
}

func queryService(id string) string {
	m, err := mgr.Connect()
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	defer func() { _ = m.Disconnect() }()
	s, err := m.OpenService(id)
	if err != nil {
		return "not installed (haify-sync install <dir>)"
	}
	defer func() { _ = s.Close() }()
	st, err := s.Query()
	if err != nil {
		return "unknown"
	}
	if st.State == svc.Running {
		return "Windows service " + id + ": running"
	}
	return fmt.Sprintf("Windows service %s: state %d", id, st.State)
}

func isWindowsService() bool {
	ok, _ := svc.IsWindowsService()
	return ok
}

type service struct {
	dir   string
	debug bool
}

func runWindowsService(dir string, debug bool) error {
	return svc.Run(serviceID(dir), &service{dir: dir, debug: debug})
}

func (s *service) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	cfg := zap.NewProductionConfig()
	cfg.OutputPaths = []string{dirsync.MetaPath(s.dir, "haify-sync.log")}
	cfg.ErrorOutputPaths = cfg.OutputPaths
	if s.debug {
		cfg.Level = zap.NewAtomicLevelAt(zapcore.DebugLevel)
	}
	log, err := cfg.Build()
	if err != nil {
		log = zap.NewNop()
	}
	zap.ReplaceGlobals(log)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- syncDir(ctx, s.dir, false, log) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case err := <-done:
			cancel()
			if err != nil {
				log.Error("sync stopped", zap.Error(err))
				return false, 1
			}
			return false, 0
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				if err := <-done; err != nil {
					log.Warn("sync stopped with an error", zap.Error(err))
				}
				_ = log.Sync()
				return false, 0
			}
		}
	}
}
