// SPDX-License-Identifier: AGPL-3.0-only

//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"
)

// serviceName is the Windows service and its event log source.
const serviceName = "ngcdb-agent"

// runAsService runs the agent under the Service Control Manager if it
// started this process, and reports whether it did. The service's command
// line is "ngcdb-agent run -config FILE" (service install writes it); a
// stop or shutdown cancels the run. Logs go to the Application event log.
func runAsService() (bool, int) {
	if is, err := svc.IsWindowsService(); err != nil || !is {
		return false, 0
	}
	elog, err := eventlog.Open(serviceName)
	if err != nil {
		return true, 1
	}
	defer elog.Close()
	w := &eventLogWriter{log: elog}
	h := &winService{args: os.Args[1:], out: w, fail: func(msg string) { _ = elog.Error(1, msg) }, gather: gatherHost}
	if err := svc.Run(serviceName, h); err != nil {
		elog.Error(1, "ngcdb-agent: "+err.Error())
		return true, 1
	}
	return true, h.code
}

type winService struct {
	args   []string
	out    io.Writer        // the run's log
	fail   func(msg string) // reports the run's error
	gather func(context.Context) (hostFacts, error)
	code   int
}

func (s *winService) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env := agentEnv{gather: s.gather, getenv: os.Getenv, stdout: s.out, stderr: s.out, now: time.Now, sweep: sweepHost}
	done := make(chan error, 1)
	go func() { done <- run(ctx, s.args, env) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case err := <-done:
			if err != nil {
				s.fail("ngcdb-agent: " + err.Error())
				s.code = 1
				return true, 1
			}
			return false, 0
		case req := <-requests:
			switch req.Cmd {
			case svc.Interrogate:
				status <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				<-done
				return false, 0
			}
		}
	}
}

// eventLogWriter sends each line slog writes to the event log, as an
// error or warning event when slog's level says so.
type eventLogWriter struct {
	log *eventlog.Log
}

func (w *eventLogWriter) Write(p []byte) (int, error) {
	for _, line := range bytes.Split(bytes.TrimRight(p, "\n"), []byte("\n")) {
		msg := string(line)
		switch {
		case strings.Contains(msg, "level=ERROR"):
			_ = w.log.Error(1, msg)
		case strings.Contains(msg, "level=WARN"):
			_ = w.log.Warning(1, msg)
		default:
			_ = w.log.Info(1, msg)
		}
	}
	return len(p), nil
}

// serviceCommand installs or removes the Windows service:
//
//	ngcdb-agent service install [-config FILE]   (after enrol; starts it)
//	ngcdb-agent service uninstall
//
// The service runs this binary as LocalSystem, starts automatically
// (delayed) and is restarted by the SCM if it stops with an error.
func serviceCommand(args []string, env agentEnv, defaultConfig string) error {
	if len(args) == 0 {
		return errors.New("usage: ngcdb-agent service install [-config FILE] | uninstall")
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("service "+sub, flag.ContinueOnError)
	fs.SetOutput(env.stderr)
	configPath := fs.String("config", defaultConfig, "agent config file the service reads")
	if err := fs.Parse(args); err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to the service manager (run as administrator): %w", err)
	}
	defer m.Disconnect()
	switch sub {
	case "install":
		return installService(m, env, *configPath)
	case "uninstall":
		return uninstallService(m, env)
	}
	return fmt.Errorf("unknown service command %q (install or uninstall)", sub)
}

func installService(m *mgr.Mgr, env agentEnv, configPath string) error {
	if _, err := loadConfig(configPath); err != nil {
		return err // enrol first
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.Abs(exe); err != nil {
		return err
	}
	if s, err := m.OpenService(serviceName); err == nil {
		s.Close()
		return fmt.Errorf("service %s exists (uninstall it first)", serviceName)
	}
	s, err := m.CreateService(serviceName, exe, mgr.Config{
		DisplayName:      "ngcdb agent",
		Description:      "Reports this host's facts, installed programs, listening ports and connections to ngcdb.",
		StartType:        mgr.StartAutomatic,
		DelayedAutoStart: true,
	}, "run", "-config", configPath)
	if err != nil {
		return fmt.Errorf("create service: %w", err)
	}
	defer s.Close()
	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: time.Minute}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, 24*60*60); err != nil {
		return fmt.Errorf("set recovery actions: %w", err)
	}
	if err := eventlog.InstallAsEventCreate(serviceName, eventlog.Error|eventlog.Warning|eventlog.Info); err != nil &&
		!strings.Contains(err.Error(), "exists") {
		return fmt.Errorf("register event log source: %w", err)
	}
	if err := s.Start(); err != nil {
		return fmt.Errorf("installed, but could not start it: %w", err)
	}
	_, err = fmt.Fprintf(env.stdout, "installed and started service %s (config %s); logs in the Application event log\n", serviceName, configPath)
	return err
}

func uninstallService(m *mgr.Mgr, env agentEnv) error {
	s, err := m.OpenService(serviceName)
	if err != nil {
		return fmt.Errorf("service %s is not installed: %w", serviceName, err)
	}
	defer s.Close()
	if st, err := s.Control(svc.Stop); err == nil {
		for i := 0; i < 30 && st.State != svc.Stopped; i++ {
			time.Sleep(time.Second)
			if st, err = s.Query(); err != nil {
				break
			}
		}
	}
	if err := s.Delete(); err != nil {
		return fmt.Errorf("delete service: %w", err)
	}
	_ = eventlog.Remove(serviceName)
	_, err = fmt.Fprintf(env.stdout, "removed service %s; the config file and its token stay (revoke the token to stop the host for good)\n", serviceName)
	return err
}

// restrictFile limits path to SYSTEM, Administrators and its owner, with
// inheritance cut: the config holds the host's token, and the default
// folder under ProgramData is readable by every user.
func restrictFile(path string) error {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;OW)")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}
