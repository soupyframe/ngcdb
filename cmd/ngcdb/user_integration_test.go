// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// ngcdb user list, disable, enable and sign-out against a real database.
func TestUserCommands(t *testing.T) {
	st, dsn := storetest.New(t)
	ctx := t.Context()
	cmd := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := user(ctx, dsn, args, &out)
		return out.String(), err
	}
	bob, err := st.UpsertUser(ctx, store.UserClaims{Issuer: "https://idp.example.com", Subject: "oid-1", Preferred: "bob@example.com", DisplayName: "Bob"})
	require.NoError(t, err)
	signIn := func() string {
		secret, _, err := st.CreateSession(ctx, bob.ID, []string{"read"}, time.Hour)
		require.NoError(t, err)
		return secret
	}
	secret := signIn()

	out, err := cmd("list")
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^bob@example.com\s+Bob\s+active\s+1\s`, out)

	out, err = cmd("sign-out", "BOB@example.com")
	require.NoError(t, err)
	assert.Equal(t, "ended 1 sessions of bob@example.com\n", out)
	_, err = st.LookupSession(ctx, secret)
	assert.ErrorIs(t, err, store.ErrBadSession)

	secret = signIn()
	out, err = cmd("disable", bob.ID)
	require.NoError(t, err)
	assert.Contains(t, out, "API tokens they hold still work")
	_, err = st.LookupSession(ctx, secret)
	assert.ErrorIs(t, err, store.ErrBadSession)
	out, err = cmd("list")
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^bob@example.com\s+Bob\s+disabled\s+0\s`, out)

	_, err = cmd("enable", "bob@example.com")
	require.NoError(t, err)
	_, err = st.LookupSession(ctx, signIn())
	assert.NoError(t, err)

	_, err = cmd("disable", "nobody@example.com")
	assert.ErrorContains(t, err, "nobody with the handle or ID")
	for _, args := range [][]string{{}, {"list", "x"}, {"disable"}, {"delete", "bob@example.com"}} {
		_, err = cmd(args...)
		assert.ErrorContains(t, err, "usage: ngcdb user")
	}
}
