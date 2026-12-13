// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

// Package storetest gives integration tests a migrated, empty Postgres
// database. One container is started per test binary; each New call gets its
// own database in it, so tests stay isolated and can run in parallel.
//
// Every package using it needs
//
//	func TestMain(m *testing.M) { storetest.Main(m) }
//
// so the container is removed even when testcontainers' Ryuk reaper is
// disabled (TESTCONTAINERS_RYUK_DISABLED=true, needed on some Docker Desktop
// setups on Windows).
package storetest

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/soupyframe/ngcdb/internal/store"
)

var (
	once      sync.Once
	container *postgres.PostgresContainer
	baseDSN   string
	initErr   error
	counter   atomic.Int64
)

// Windows defaults for testcontainers-go (v0.45.0) Docker discovery.
//
// With DOCKER_HOST unset, testcontainers finds the Docker host by os.Stat-ing
// the default named pipe (//./pipe/docker_engine). When several test
// binaries start at once (go test ./... runs packages in parallel), that
// Stat can fail while the pipe is busy, and discovery falls through to its
// last option, which on Windows always errors with "rootless Docker is not
// supported on Windows". Setting DOCKER_HOST to the same default pipe skips
// the Stat; testcontainers still pings the host before using it.
//
// Separately, testcontainers only recognises Docker Desktop when `docker
// info` reports the OS as exactly "Docker Desktop" (newer versions report
// "Docker Desktop (containerized)"), so it would derive the in-VM socket path
// from DOCKER_HOST instead. The socket override gives it the path it uses
// for Docker Desktop (only relevant when the Ryuk reaper is enabled).
//
// Values already set in the environment always win.
var windowsDockerDefaults = map[string]string{
	"DOCKER_HOST":                           "npipe:////./pipe/docker_engine",
	"TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE": "//var/run/docker.sock",
}

func init() {
	if runtime.GOOS != "windows" {
		return
	}
	for key, value := range windowsDockerDefaults {
		if _, set := os.LookupEnv(key); !set {
			_ = os.Setenv(key, value)
		}
	}
}

// Main runs the package's tests, then removes the container if one started.
func Main(m *testing.M) {
	code := m.Run()
	if container != nil {
		if err := container.Terminate(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, "storetest: terminate container:", err)
		}
	}
	os.Exit(code)
}

// New returns a Store on a fresh, migrated database, and its DSN.
// Requires Docker.
func New(t *testing.T) (*store.Store, string) {
	t.Helper()
	ctx := context.Background()
	once.Do(func() {
		container, initErr = postgres.Run(ctx, "postgres:16-alpine",
			postgres.WithDatabase("ngcdb"),
			postgres.WithUsername("ngcdb"),
			postgres.WithPassword("test_only_password"),
			postgres.BasicWaitStrategies(),
		)
		if initErr != nil {
			return
		}
		baseDSN, initErr = container.ConnectionString(ctx, "sslmode=disable")
	})
	require.NoError(t, initErr, "start Postgres container (is Docker running?)")

	name := fmt.Sprintf("t%d", counter.Add(1))
	conn, err := pgx.Connect(ctx, baseDSN)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	require.NoError(t, conn.Close(ctx))

	u, err := url.Parse(baseDSN)
	require.NoError(t, err)
	u.Path = "/" + name
	dsn := u.String()

	require.NoError(t, store.MigrateUp(dsn))
	st, err := store.Open(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(st.Close)
	return st, dsn
}
