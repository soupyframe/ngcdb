// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func changeCount(t *testing.T, dsn, entity string) int {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(ctx)
	var n int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM change_log WHERE entity = $1`, entity).Scan(&n))
	return n
}

func TestUserUpsert(t *testing.T) {
	ctx := context.Background()
	st, dsn := storetest.New(t)
	c := store.UserClaims{Issuer: "https://idp.example.com", Subject: "oid-1", TenantID: "tid-1", ObjectID: "oid-1",
		Preferred: "alice@example.com", DisplayName: "Alice", Email: "alice@example.com"}

	u, err := st.UpsertUser(ctx, c)
	require.NoError(t, err)
	assert.Equal(t, "alice@example.com", u.Handle)
	assert.Equal(t, "tid-1", u.TenantID)
	assert.NotNil(t, u.LastSignInAt)
	assert.Equal(t, 1, changeCount(t, dsn, "app_user"))

	// The same person again changes nothing worth a log row.
	u2, err := st.UpsertUser(ctx, c)
	require.NoError(t, err)
	assert.Equal(t, u.ID, u2.ID)
	assert.Equal(t, 1, changeCount(t, dsn, "app_user"))

	// A new display name is logged; the handle stays.
	c.DisplayName, c.Preferred = "Alice B.", "alice.b@example.com"
	u3, err := st.UpsertUser(ctx, c)
	require.NoError(t, err)
	assert.Equal(t, "alice@example.com", u3.Handle)
	assert.Equal(t, "Alice B.", u3.DisplayName)
	assert.Equal(t, 2, changeCount(t, dsn, "app_user"))
	hist, err := st.EntityHistory(ctx, store.EntityAppUser, u.ID, 10)
	require.NoError(t, err)
	require.Len(t, hist, 2)
	assert.Equal(t, "user:alice@example.com", hist[0].Actor)

	// Same name, another person: a distinct handle. Unsafe characters, and
	// an attempt to look like another actor, are flattened.
	other, err := st.UpsertUser(ctx, store.UserClaims{Issuer: c.Issuer, Subject: "oid-2", Preferred: "ALICE@example.com"})
	require.NoError(t, err)
	assert.Equal(t, "ALICE@example.com-2", other.Handle)
	evil, err := st.UpsertUser(ctx, store.UserClaims{Issuer: c.Issuer, Subject: "oid-3", Preferred: "token:admin\nuser:x"})
	require.NoError(t, err)
	assert.Equal(t, "token-admin-user-x", evil.Handle)
	blank, err := st.UpsertUser(ctx, store.UserClaims{Issuer: c.Issuer, Subject: "oid-4", Preferred: "  "})
	require.NoError(t, err)
	assert.Equal(t, "user", blank.Handle)
	// Another issuer with the same subject is another person.
	foreign, err := st.UpsertUser(ctx, store.UserClaims{Issuer: "https://other.example.com", Subject: "oid-1", Preferred: "alice@example.com"})
	require.NoError(t, err)
	assert.NotEqual(t, u.ID, foreign.ID)
	assert.Equal(t, "alice@example.com-3", foreign.Handle, "handles are unique ignoring case")

	users, err := st.ListUsers(ctx)
	require.NoError(t, err)
	assert.Len(t, users, 5)

	_, err = st.UpsertUser(ctx, store.UserClaims{Issuer: c.Issuer})
	assert.Error(t, err)
}

func TestSessions(t *testing.T) {
	ctx := context.Background()
	st, dsn := storetest.New(t)
	u, err := st.UpsertUser(ctx, store.UserClaims{Issuer: "https://idp.example.com", Subject: "s1", Preferred: "bob"})
	require.NoError(t, err)
	adminA := store.Actor{Name: "user:root", Source: "ui"}

	secret, sess, err := st.CreateSession(ctx, u.ID, []string{"read", "write"}, time.Hour)
	require.NoError(t, err)
	assert.Contains(t, secret, store.SessionPrefix)
	got, err := st.LookupSession(ctx, secret)
	require.NoError(t, err)
	assert.Equal(t, sess.ID, got.ID)
	assert.Equal(t, []string{"read", "write"}, got.Scopes)
	assert.Equal(t, "bob", got.User.Handle)

	_, err = st.LookupSession(ctx, "ngcdb_s_wrong")
	assert.ErrorIs(t, err, store.ErrBadSession)
	_, err = st.LookupSession(ctx, "nope")
	assert.ErrorIs(t, err, store.ErrBadSession)

	// Scopes outside the three roles are refused by the database.
	_, _, err = st.CreateSession(ctx, u.ID, []string{"write"}, time.Hour)
	assert.Error(t, err)

	// The secret is not stored.
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(ctx)
	var n int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM session WHERE token_hash = convert_to($1, 'UTF8')`, secret).Scan(&n))
	assert.Zero(t, n)

	ok, err := st.RevokeSession(ctx, store.Actor{Name: "user:bob", Source: "ui"}, secret)
	require.NoError(t, err)
	assert.True(t, ok)
	_, err = st.LookupSession(ctx, secret)
	assert.ErrorIs(t, err, store.ErrBadSession)
	ok, err = st.RevokeSession(ctx, adminA, secret)
	require.NoError(t, err)
	assert.False(t, ok, "already revoked: no second entry")
	assert.Equal(t, 1, changeCount(t, dsn, "session"))

	// Disabling a person ends their sessions at once, and is logged once.
	s1, _, err := st.CreateSession(ctx, u.ID, []string{"read"}, time.Hour)
	require.NoError(t, err)
	s2, _, err := st.CreateSession(ctx, u.ID, []string{"read"}, time.Hour)
	require.NoError(t, err)
	d, err := st.SetUserDisabled(ctx, adminA, u.ID, true)
	require.NoError(t, err)
	assert.True(t, d.Disabled)
	for _, s := range []string{s1, s2} {
		_, err = st.LookupSession(ctx, s)
		assert.ErrorIs(t, err, store.ErrBadSession)
	}
	_, err = st.SetUserDisabled(ctx, adminA, u.ID, true)
	require.NoError(t, err)
	assert.Equal(t, 3, changeCount(t, dsn, "session"))
	assert.Equal(t, 2, changeCount(t, dsn, "app_user"), "create + disable; the repeat is a no-op")
	// A disabled person's sign-in is neither recorded nor changes their name.
	again, err := st.UpsertUser(ctx, store.UserClaims{Issuer: u.Issuer, Subject: u.Subject, DisplayName: "Changed"})
	require.NoError(t, err)
	assert.True(t, again.Disabled)
	assert.Empty(t, again.DisplayName)
	_, err = st.SetUserDisabled(ctx, adminA, "00000000-0000-0000-0000-000000000000", true)
	assert.ErrorIs(t, err, store.ErrNotFound)
	_, err = st.SetUserDisabled(ctx, adminA, u.ID, false)
	require.NoError(t, err)

	// A session past its expiry stops working, and is purged after the grace.
	exp, _, err := st.CreateSession(ctx, u.ID, []string{"read"}, time.Hour)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `UPDATE session SET expires_at = now() - interval '2 days'`)
	require.NoError(t, err)
	_, err = st.LookupSession(ctx, exp)
	assert.ErrorIs(t, err, store.ErrBadSession)
	purged, err := st.PurgeSessions(ctx, 24*time.Hour)
	require.NoError(t, err)
	assert.EqualValues(t, 4, purged)
}

// The down migration works with rows present: the append-only change_log keeps
// its entries, so the narrower entity check only applies to new rows.
func TestOIDCMigrationDown(t *testing.T) {
	ctx := context.Background()
	st, dsn := storetest.New(t)
	u, err := st.UpsertUser(ctx, store.UserClaims{Issuer: "https://idp.example.com", Subject: "s1", Preferred: "bob"})
	require.NoError(t, err)
	_, _, err = st.CreateSession(ctx, u.ID, []string{"read"}, time.Hour)
	require.NoError(t, err)

	_, file, _, _ := runtime.Caller(0)
	down, err := os.ReadFile(filepath.Join(filepath.Dir(file), "migrations", "000016_oidc_signin.down.sql"))
	require.NoError(t, err)
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, string(down))
	require.NoError(t, err)

	var tables int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE tablename IN ('app_user','session')`).Scan(&tables))
	assert.Zero(t, tables)
	assert.Equal(t, 1, changeCount(t, dsn, "app_user"), "history stays")
	_, err = conn.Exec(ctx, `INSERT INTO change_log (actor, source, entity, entity_id, op, ci_ids, diff)
		VALUES ('x', 'x', 'app_user', 'x', 'create', '{}', '[]')`)
	assert.Error(t, err, "new rows of the removed entity are refused")
}
