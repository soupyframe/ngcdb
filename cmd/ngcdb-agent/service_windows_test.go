// SPDX-License-Identifier: AGPL-3.0-only

//go:build windows

package main

import (
	"bytes"
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows/svc"
)

// syncBuffer is a bytes.Buffer safe for the run goroutine and the test.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The service handler speaks the SCM protocol: start pending, running,
// then on Stop it cancels the run loop and stops cleanly.
func TestWindowsServiceStop(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent.json")
	require.NoError(t, saveConfig(cfgPath, config{URL: "http://127.0.0.1:1", Host: "app01.example.local",
		Token: "ngcdb_x", Source: "agent", State: filepath.Join(dir, "state.json")}))
	var out syncBuffer
	var failed []string
	s := &winService{args: []string{"run", "-config", cfgPath}, out: &out,
		fail:   func(msg string) { failed = append(failed, msg) },
		gather: func(context.Context) (hostFacts, error) { return hostFacts{Hostname: "app01"}, nil }}

	requests := make(chan svc.ChangeRequest)
	status := make(chan svc.Status, 10)
	done := make(chan [2]any, 1)
	go func() {
		specific, code := s.Execute(nil, requests, status)
		done <- [2]any{specific, code}
	}()
	assert.Equal(t, svc.StartPending, (<-status).State)
	running := <-status
	assert.Equal(t, svc.Running, running.State)
	assert.Equal(t, svc.AcceptStop|svc.AcceptShutdown, running.Accepts)

	require.Eventually(t, func() bool { return bytes.Contains([]byte(out.String()), []byte("snapshot not sent")) },
		10*time.Second, 50*time.Millisecond, "the run loop logs to the service's writer")
	requests <- svc.ChangeRequest{Cmd: svc.Interrogate, CurrentStatus: running}
	assert.Equal(t, running, <-status)
	requests <- svc.ChangeRequest{Cmd: svc.Stop}
	assert.Equal(t, svc.StopPending, (<-status).State)
	assert.Equal(t, [2]any{false, uint32(0)}, <-done)
	assert.Empty(t, failed)

	// A run that fails (no config) stops the service with an error, so the
	// SCM's recovery actions restart it.
	s = &winService{args: []string{"run", "-config", filepath.Join(dir, "missing.json")}, out: &out,
		fail: func(msg string) { failed = append(failed, msg) }, gather: s.gather}
	status = make(chan svc.Status, 10)
	specific, code := s.Execute(nil, make(chan svc.ChangeRequest), status)
	assert.True(t, specific)
	assert.Equal(t, uint32(1), code)
	require.Len(t, failed, 1)
	assert.Contains(t, failed[0], "enrol first")
}
