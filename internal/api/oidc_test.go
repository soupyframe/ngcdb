// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

var fullEnv = map[string]string{
	EnvOIDCIssuer:       "https://login.example.com/00000000-0000-0000-0000-000000000000/v2.0",
	EnvOIDCClientID:     "11111111-1111-1111-1111-111111111111",
	EnvOIDCClientSecret: "not-a-real-secret",
	EnvExternalURL:      "https://ngcdb.example.com/",
}

func with(extra map[string]string) map[string]string {
	m := map[string]string{}
	for k, v := range fullEnv {
		m[k] = v
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestOIDCConfigFromEnv(t *testing.T) {
	c, err := OIDCConfigFromEnv(env(nil))
	require.NoError(t, err)
	assert.Nil(t, c, "nothing set is off")

	c, err = OIDCConfigFromEnv(env(map[string]string{EnvOIDCIssuer: "", EnvSessionLength: " "}))
	require.NoError(t, err)
	assert.Nil(t, c, "empty values count as unset")

	c, err = OIDCConfigFromEnv(env(fullEnv))
	require.NoError(t, err)
	require.NotNil(t, c)
	assert.Equal(t, "https://ngcdb.example.com", c.ExternalURL)
	assert.Equal(t, "https://ngcdb.example.com/auth/callback", c.RedirectURL())
	assert.Equal(t, DefaultSessionLength, c.SessionLength)
	assert.True(t, c.Secure())

	c, err = OIDCConfigFromEnv(env(with(map[string]string{EnvSessionLength: "2h"})))
	require.NoError(t, err)
	assert.Equal(t, 2*time.Hour, c.SessionLength)

	c, err = OIDCConfigFromEnv(env(with(map[string]string{
		EnvExternalURL: "http://localhost:8080", EnvCookieSecure: "false", EnvOIDCIssuer: "http://127.0.0.1:9000"})))
	require.NoError(t, err)
	assert.False(t, c.Secure())

	bad := map[string]map[string]string{
		"missing secret":        {EnvOIDCClientSecret: ""},
		"missing issuer":        {EnvOIDCIssuer: ""},
		"missing external url":  {EnvExternalURL: ""},
		"issuer over http":      {EnvOIDCIssuer: "http://login.example.com/x"},
		"issuer not a URL":      {EnvOIDCIssuer: "login.example.com"},
		"external with path":    {EnvExternalURL: "https://ngcdb.example.com/app"},
		"external with query":   {EnvExternalURL: "https://ngcdb.example.com?x=1"},
		"http without opt-out":  {EnvExternalURL: "http://localhost:8080"},
		"insecure cookie, host": {EnvCookieSecure: "false"},
		"cookie bad value":      {EnvCookieSecure: "no"},
		"session too short":     {EnvSessionLength: "1s"},
		"session too long":      {EnvSessionLength: "9000h"},
		"session not duration":  {EnvSessionLength: "eight"},
	}
	for name, extra := range bad {
		_, err := OIDCConfigFromEnv(env(with(extra)))
		assert.Error(t, err, name)
	}
	// A secret on its own, or just an optional setting, is a half-set configuration.
	_, err = OIDCConfigFromEnv(env(map[string]string{EnvOIDCClientSecret: "x"}))
	assert.ErrorContains(t, err, "half configured")
	_, err = OIDCConfigFromEnv(env(map[string]string{EnvSessionLength: "4h"}))
	assert.ErrorContains(t, err, "half configured")
}

func TestProviderName(t *testing.T) {
	for issuer, want := range map[string]string{
		"https://login.microsoftonline.com/00000000-0000-0000-0000-000000000000/v2.0": "Microsoft",
		"https://LOGIN.microsoftonline.com/x/v2.0":                                    "Microsoft",
		"https://login.microsoftonline.us/x/v2.0":                                     "Microsoft",
		"https://login.microsoftonline.com.example.com/x":                             "",
		"https://id.example.com/login.microsoftonline.com":                            "",
	} {
		assert.Equal(t, want, (&OIDCConfig{Issuer: issuer}).ProviderName(), issuer)
	}
}

func TestSafeNext(t *testing.T) {
	ok := []string{"/", "/ci/abc", "/#/cis/123", "/#/", "/#/cis?type=vm&q=a%20b", "/?q=a&b=c#/x", "/a%2Fb"}
	for _, n := range ok {
		assert.Equal(t, n, safeNext(n), n)
	}
	bad := []string{"", "//evil.example", "/\\evil.example", "https://evil.example", "http:/evil", "evil.example",
		"javascript:alert(1)", "/\r\nSet-Cookie: x=y", "/a\tb", "/auth/login", "/auth/callback?code=1", "///evil", "/\x00"}
	for _, n := range bad {
		assert.Equal(t, "/", safeNext(n), n)
	}
}

func TestScopesForRoles(t *testing.T) {
	role, sc := scopesForRoles([]string{"reader", "admin", "other"})
	assert.Equal(t, "admin", role)
	assert.Equal(t, []string{"read", "write", "admin"}, sc)
	role, sc = scopesForRoles([]string{"editor", "reader"})
	assert.Equal(t, "editor", role)
	assert.Equal(t, []string{"read", "write"}, sc)
	role, sc = scopesForRoles([]string{"reader"})
	assert.Equal(t, "reader", role)
	assert.Equal(t, []string{"read"}, sc)
	for _, none := range [][]string{nil, {}, {"Admin"}, {"owner"}, {"admin "}} {
		role, sc = scopesForRoles(none)
		assert.Empty(t, role)
		assert.Nil(t, sc)
	}
	assert.Equal(t, "editor", roleOfScopes([]string{"read", "write"}))
	assert.Empty(t, roleOfScopes([]string{"write"}))
}

func TestCookieAttributes(t *testing.T) {
	secure := &oidcService{cfg: &OIDCConfig{}}
	w := httptest.NewRecorder()
	secure.setCookie(w, sessionCookieBase, "v", "/", time.Hour)
	c := w.Result().Cookies()[0]
	assert.Equal(t, "__Host-ngcdb_session", c.Name)
	assert.True(t, c.HttpOnly)
	assert.True(t, c.Secure)
	assert.Equal(t, http.SameSiteLaxMode, c.SameSite)
	assert.Equal(t, "/", c.Path)
	assert.Empty(t, c.Domain)
	assert.Equal(t, 3600, c.MaxAge)

	plain := &oidcService{cfg: &OIDCConfig{InsecureCookie: true}}
	w = httptest.NewRecorder()
	plain.setCookie(w, sessionCookieBase, "v", "/", time.Hour)
	c = w.Result().Cookies()[0]
	assert.Equal(t, "ngcdb_session", c.Name)
	assert.False(t, c.Secure)
	assert.True(t, c.HttpOnly)

	w = httptest.NewRecorder()
	secure.setCookie(w, sessionCookieBase, "", "/", -1)
	assert.Equal(t, -1, w.Result().Cookies()[0].MaxAge)
}

func TestTruncateKeepsRunes(t *testing.T) {
	assert.Equal(t, "ééé", truncate("ééééé", 3))
	assert.Equal(t, "ab", truncate("ab", 5))
}
