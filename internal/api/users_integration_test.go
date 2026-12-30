// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/store"
)

// An administrator ends a person's sessions or shuts them out, and it takes
// effect on that person's next request.
func TestManageUsers(t *testing.T) {
	e := newSignInEnv(t, nil)
	signIn := func(oid, name, role string) *browser {
		t.Helper()
		b := newBrowser(t, e.srv.URL)
		require.Equal(t, http.StatusSeeOther, b.signIn(e.idp, person(oid, name, role), nil, "").StatusCode)
		return b
	}
	status := func(b *browser, method, path string, body any) (int, string) {
		t.Helper()
		r, out := b.do(method, path, nil, body)
		return r.StatusCode, string(out)
	}
	alive := func(b *browser) bool { code, _ := status(b, "GET", "/api/me", nil); return code == http.StatusOK }

	admin := signIn("oid-1", "erin", "admin")
	laptop, phone := signIn("oid-2", "bob", "reader"), signIn("oid-2", "bob", "editor")

	list := func() map[string]api.User {
		t.Helper()
		code, out := status(admin, "GET", "/api/users", nil)
		require.Equal(t, http.StatusOK, code, out)
		var users []api.User
		require.NoError(t, json.Unmarshal([]byte(out), &users))
		m := map[string]api.User{}
		for _, u := range users {
			m[u.Handle] = u
		}
		return m
	}
	users := list()
	require.Len(t, users, 2)
	erin, bob := users["erin@example.com"], users["bob@example.com"]
	assert.Equal(t, 1, erin.Sessions)
	assert.Equal(t, "admin", erin.Role)
	assert.Equal(t, 2, bob.Sessions)
	assert.Equal(t, "editor", bob.Role, "the strongest open session")
	require.NotNil(t, bob.SessionsEnd)
	assert.False(t, bob.Disabled)

	// Administrators only, reads included.
	for _, r := range [][2]string{{"GET", "/api/users"}, {"GET", "/api/users/" + erin.ID}, {"PATCH", "/api/users/" + erin.ID},
		{"DELETE", "/api/users/" + erin.ID + "/sessions"}, {"GET", "/api/users/" + erin.ID + "/history"}} {
		code, out := status(phone, r[0], r[1], nil)
		assert.Equal(t, http.StatusForbidden, code, "%s %s", r[0], r[1])
		assert.Contains(t, out, `needs the \"admin\" scope`)
	}

	// Signed out everywhere, but free to sign in again.
	code, out := status(admin, "DELETE", "/api/users/"+bob.ID+"/sessions?source=ui", nil)
	assert.Equal(t, http.StatusOK, code)
	assert.JSONEq(t, `{"ended": 2}`, out)
	assert.False(t, alive(laptop))
	assert.False(t, alive(phone))
	assert.True(t, alive(admin), "nobody else is signed out")
	assert.Equal(t, 2, e.count(t, `SELECT count(*) FROM change_log WHERE entity = 'session' AND actor = 'user:erin@example.com' AND source = 'ui'`))
	bob = list()["bob@example.com"]
	assert.Zero(t, bob.Sessions)
	assert.Empty(t, bob.Role)
	assert.Nil(t, bob.SessionsEnd)
	_, out = status(admin, "DELETE", "/api/users/"+bob.ID+"/sessions", nil)
	assert.JSONEq(t, `{"ended": 0}`, out)

	// Disabled: out at once, and refused at the next sign-in.
	laptop = signIn("oid-2", "bob", "editor")
	require.True(t, alive(laptop))
	code, out = status(admin, "PATCH", "/api/users/"+bob.ID, map[string]any{"disabled": true, "source": "ui"})
	require.Equal(t, http.StatusOK, code, out)
	assert.Contains(t, out, `"disabled": true`)
	assert.Contains(t, out, `"sessions": 0`)
	assert.False(t, alive(laptop))
	refused := newBrowser(t, e.srv.URL)
	assert.Equal(t, http.StatusForbidden, refused.signIn(e.idp, person("oid-2", "bob", "editor"), nil, "").StatusCode)

	// Enabling lets them sign in; it revives no old session, not even one
	// that a sign-in racing with the disabling left behind.
	_, _, err := e.st.CreateSession(t.Context(), bob.ID, []string{"read"}, api.DefaultSessionLength)
	require.NoError(t, err)
	code, out = status(admin, "PATCH", "/api/users/"+bob.ID, map[string]any{"disabled": false})
	require.Equal(t, http.StatusOK, code, out)
	assert.Contains(t, out, `"sessions": 0`)
	assert.False(t, alive(laptop))
	assert.True(t, alive(signIn("oid-2", "bob", "reader")))

	code, out = status(admin, "GET", "/api/users/"+bob.ID+"/history", nil)
	require.Equal(t, http.StatusOK, code)
	var hist []store.Change
	require.NoError(t, json.Unmarshal([]byte(out), &hist))
	require.Len(t, hist, 3, "disabled, enabled and the first sign-in")
	assert.Equal(t, "user:erin@example.com", hist[0].Actor)

	// Nobody shuts themselves out, but a token (the way back in) may.
	code, out = status(admin, "PATCH", "/api/users/"+erin.ID, map[string]any{"disabled": true})
	assert.Equal(t, http.StatusConflict, code)
	assert.Contains(t, out, "disable yourself")
	assert.True(t, alive(admin))
	bearer := map[string]string{"Authorization": "Bearer " + token}
	r, _ := newBrowser(t, e.srv.URL).do("PATCH", "/api/users/"+erin.ID, bearer, map[string]any{"disabled": true})
	assert.Equal(t, http.StatusOK, r.StatusCode)
	assert.False(t, alive(admin))

	for _, c := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"PATCH", "/api/users/" + bob.ID, map[string]any{}, http.StatusUnprocessableEntity},
		{"PATCH", "/api/users/" + bob.ID, map[string]any{"disabled": true, "role": "admin"}, http.StatusBadRequest},
		{"PATCH", "/api/users/00000000-0000-4000-8000-000000000001", map[string]any{"disabled": true}, http.StatusNotFound},
		{"DELETE", "/api/users/00000000-0000-4000-8000-000000000001/sessions", nil, http.StatusNotFound},
		{"GET", "/api/users/00000000-0000-4000-8000-000000000001", nil, http.StatusNotFound},
	} {
		r, out := newBrowser(t, e.srv.URL).do(c.method, c.path, bearer, c.body)
		assert.Equal(t, c.want, r.StatusCode, "%s %s: %s", c.method, c.path, out)
	}
}
