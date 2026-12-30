// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

const (
	fakeClientID     = "11111111-1111-1111-1111-111111111111"
	fakeClientSecret = "not-a-real-secret"
)

// fakeIdP is a minimal OpenID Connect provider: discovery, keys and a token
// endpoint that checks the code, client secret and PKCE verifier.
type fakeIdP struct {
	t    *testing.T
	srv  *httptest.Server
	key  *rsa.PrivateKey
	down atomic.Bool // answer 503 to everything

	mu    sync.Mutex
	codes map[string]pendingCode
}

type pendingCode struct {
	challenge string
	claims    map[string]any
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	p := &fakeIdP{t: t, key: key, codes: map[string]pendingCode{}}
	p.srv = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakeIdP) URL() string { return p.srv.URL }

func (p *fakeIdP) serve(w http.ResponseWriter, r *http.Request) {
	if p.down.Load() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": p.URL(), "authorization_endpoint": p.URL() + "/authorize", "token_endpoint": p.URL() + "/token",
			"jwks_uri": p.URL() + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	case "/keys":
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &p.key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	case "/token":
		p.token(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (p *fakeIdP) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id, secret, _ := r.BasicAuth()
	if id == "" {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	p.mu.Lock()
	pc, ok := p.codes[r.PostForm.Get("code")]
	delete(p.codes, r.PostForm.Get("code")) // a code works once
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || id != fakeClientID || secret != fakeClientSecret ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != pc.challenge {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: p.key, KeyID: "k1"}}, nil)
	require.NoError(p.t, err)
	raw, err := jwt.Signed(signer).Claims(pc.claims).Serialize()
	require.NoError(p.t, err)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "unused", "token_type": "Bearer", "expires_in": 3600, "id_token": raw})
}

// grant plays the person approving the sign-in that loc (the authorize URL a
// /auth/login answered with) starts: it returns the callback query. mod may
// change the ID token's claims.
func (p *fakeIdP) grant(loc string, who map[string]any, mod func(map[string]any)) url.Values {
	p.t.Helper()
	u, err := url.Parse(loc)
	require.NoError(p.t, err)
	q := u.Query()
	assert.Equal(p.t, "code", q.Get("response_type"))
	assert.Equal(p.t, "S256", q.Get("code_challenge_method"))
	assert.Equal(p.t, fakeClientID, q.Get("client_id"))
	assert.NotEmpty(p.t, q.Get("state"))
	claims := map[string]any{
		"iss": p.URL(), "aud": fakeClientID, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
		"nonce": q.Get("nonce"),
	}
	for k, v := range who {
		claims[k] = v
	}
	if mod != nil {
		mod(claims)
	}
	codeb := make([]byte, 12)
	_, _ = rand.Read(codeb)
	code := base64.RawURLEncoding.EncodeToString(codeb)
	p.mu.Lock()
	p.codes[code] = pendingCode{challenge: q.Get("code_challenge"), claims: claims}
	p.mu.Unlock()
	return url.Values{"code": {code}, "state": {q.Get("state")}}
}

// browser is a cookie-keeping client that doesn't follow redirects.
type browser struct {
	t    *testing.T
	base string
	c    *http.Client
}

func newBrowser(t *testing.T, base string) *browser {
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	return &browser{t: t, base: base, c: &http.Client{Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (b *browser) do(method, path string, hdr map[string]string, body any) (*http.Response, []byte) {
	b.t.Helper()
	var rd io.Reader
	if body != nil {
		j, err := json.Marshal(body)
		require.NoError(b.t, err)
		rd = bytes.NewReader(j)
	}
	req, err := http.NewRequest(method, b.base+path, rd)
	require.NoError(b.t, err)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := b.c.Do(req)
	require.NoError(b.t, err)
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	require.NoError(b.t, err)
	return resp, out
}

func (b *browser) hasCookie(name string) bool {
	u, _ := url.Parse(b.base)
	for _, c := range b.c.Jar.Cookies(u) {
		if c.Name == name {
			return true
		}
	}
	return false
}

// signIn runs the whole flow and returns the callback's response.
func (b *browser) signIn(idp *fakeIdP, who map[string]any, mod func(map[string]any), next string) *http.Response {
	b.t.Helper()
	path := "/auth/login"
	if next != "" {
		path += "?next=" + url.QueryEscape(next)
	}
	resp, _ := b.do("GET", path, nil, nil)
	require.Equal(b.t, http.StatusFound, resp.StatusCode)
	q := idp.grant(resp.Header.Get("Location"), who, mod)
	resp, _ = b.do("GET", "/auth/callback?"+q.Encode(), nil, nil)
	return resp
}

type signInEnv struct {
	st  *store.Store
	dsn string
	idp *fakeIdP
	srv *httptest.Server
}

func newSignInEnv(t *testing.T, mod func(*api.OIDCConfig)) *signInEnv {
	t.Helper()
	return newSignInEnvLog(t, mod, nil)
}

func newSignInEnvLog(t *testing.T, mod func(*api.OIDCConfig), log *slog.Logger) *signInEnv {
	t.Helper()
	st, dsn := storetest.New(t)
	_, err := st.EnsureBootstrapToken(context.Background(), token)
	require.NoError(t, err)
	idp := newFakeIdP(t)
	var h atomic.Pointer[http.Handler]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(*h.Load()).ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	cfg, err := api.OIDCConfigFromEnv(func(k string) string {
		return map[string]string{
			api.EnvOIDCIssuer: idp.URL(), api.EnvOIDCClientID: fakeClientID, api.EnvOIDCClientSecret: fakeClientSecret,
			api.EnvExternalURL: srv.URL, api.EnvCookieSecure: "false",
		}[k]
	})
	require.NoError(t, err)
	if mod != nil {
		mod(cfg)
	}
	var handler http.Handler = api.New(st, log, api.WithOIDC(cfg))
	h.Store(&handler)
	return &signInEnv{st: st, dsn: dsn, idp: idp, srv: srv}
}

func (e *signInEnv) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, e.dsn)
	require.NoError(t, err)
	defer conn.Close(ctx)
	var n int
	require.NoError(t, conn.QueryRow(ctx, query, args...).Scan(&n))
	return n
}

func (e *signInEnv) sql(t *testing.T, query string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, e.dsn)
	require.NoError(t, err)
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, query)
	require.NoError(t, err)
}

func person(oid, name string, roles ...string) map[string]any {
	return map[string]any{"sub": "pairwise-" + oid, "oid": oid, "tid": "22222222-2222-2222-2222-222222222222",
		"preferred_username": name + "@example.com", "name": strings.ToUpper(name[:1]) + name[1:], "email": name + "@example.com",
		"roles": roles}
}

const sessionCookie = "ngcdb_session"

func TestSignInRoles(t *testing.T) {
	e := newSignInEnv(t, nil)
	cases := []struct {
		role                      string
		canRead, canWrite, canAdm bool
	}{
		{"reader", true, false, false},
		{"editor", true, true, false},
		{"admin", true, true, true},
	}
	for _, c := range cases {
		t.Run(c.role, func(t *testing.T) {
			b := newBrowser(t, e.srv.URL)
			resp := b.signIn(e.idp, person("oid-"+c.role, c.role, c.role), nil, "")
			require.Equal(t, http.StatusSeeOther, resp.StatusCode)
			assert.Equal(t, "/", resp.Header.Get("Location"))
			assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
			require.True(t, b.hasCookie(sessionCookie))

			status := func(method, path string, body any) int {
				r, _ := b.do(method, path, nil, body)
				return r.StatusCode
			}
			want := func(ok bool) int {
				if ok {
					return http.StatusOK
				}
				return http.StatusForbidden
			}
			assert.Equal(t, want(c.canRead), status("GET", "/api/types", nil))
			assert.Equal(t, want(c.canAdm), status("GET", "/api/tokens", nil))
			// POST /api/types with no body is a 4xx, never a 403, if writing is allowed.
			code := status("POST", "/api/types", map[string]any{})
			if c.canWrite {
				assert.NotEqual(t, http.StatusForbidden, code)
				assert.NotEqual(t, http.StatusUnauthorized, code)
			} else {
				assert.Equal(t, http.StatusForbidden, code)
			}

			_, out := b.do("GET", "/api/me", nil, nil)
			var me struct {
				Kind   string   `json:"kind"`
				Role   string   `json:"role"`
				Name   string   `json:"name"`
				Scopes []string `json:"scopes"`
				User   struct {
					Handle   string `json:"handle"`
					TenantID string `json:"tenant_id"`
					ObjectID string `json:"object_id"`
				} `json:"user"`
			}
			require.NoError(t, json.Unmarshal(out, &me), string(out))
			assert.Equal(t, "user", me.Kind)
			assert.Equal(t, c.role, me.Role)
			assert.Equal(t, c.role+"@example.com", me.Name)
			assert.Equal(t, me.Name, me.User.Handle)
			assert.Equal(t, "oid-"+c.role, me.User.ObjectID)
			assert.NotEmpty(t, me.Scopes)
		})
	}

	// Bearer tokens answer /api/me as before, with kind "token".
	b := newBrowser(t, e.srv.URL)
	_, out := b.do("GET", "/api/me", map[string]string{"Authorization": "Bearer " + token}, nil)
	var me map[string]any
	require.NoError(t, json.Unmarshal(out, &me))
	assert.Equal(t, "token", me["kind"])
	assert.Equal(t, "admin", me["name"])
	assert.NotContains(t, me, "user")
}

func TestSignInRefused(t *testing.T) {
	e := newSignInEnv(t, nil)
	ctx := context.Background()
	editor := person("oid-1", "erin", "editor")

	cases := map[string]struct {
		mod    func(map[string]any)
		status int
	}{
		"no role":        {func(c map[string]any) { delete(c, "roles") }, http.StatusForbidden},
		"unknown role":   {func(c map[string]any) { c["roles"] = []string{"owner", "Admin"} }, http.StatusForbidden},
		"wrong nonce":    {func(c map[string]any) { c["nonce"] = "other" }, http.StatusBadRequest},
		"no nonce":       {func(c map[string]any) { delete(c, "nonce") }, http.StatusBadRequest},
		"wrong audience": {func(c map[string]any) { c["aud"] = "someone-else" }, http.StatusBadGateway},
		"wrong issuer":   {func(c map[string]any) { c["iss"] = "https://evil.example.com" }, http.StatusBadGateway},
		"expired":        {func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, http.StatusBadGateway},
		"no subject":     {func(c map[string]any) { delete(c, "sub"); delete(c, "oid"); delete(c, "tid") }, http.StatusBadGateway},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b := newBrowser(t, e.srv.URL)
			resp := b.signIn(e.idp, editor, c.mod, "")
			assert.Equal(t, c.status, resp.StatusCode)
			assert.Empty(t, resp.Header.Get("Location"))
			assert.False(t, b.hasCookie(sessionCookie))
			assert.Contains(t, resp.Header.Get("Content-Type"), "text/html")
			assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
		})
	}
	users, err := e.st.ListUsers(ctx)
	require.NoError(t, err)
	assert.Empty(t, users, "none of those signed anyone in")

	t.Run("wrong state", func(t *testing.T) {
		b := newBrowser(t, e.srv.URL)
		resp, _ := b.do("GET", "/auth/login", nil, nil)
		q := e.idp.grant(resp.Header.Get("Location"), editor, nil)
		q.Set("state", "forged")
		resp, body := b.do("GET", "/auth/callback?"+q.Encode(), nil, nil)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.False(t, b.hasCookie(sessionCookie))
		assert.NotContains(t, string(body), q.Get("code"), "the page doesn't echo the code")
	})
	t.Run("callback without a started sign-in", func(t *testing.T) {
		login := newBrowser(t, e.srv.URL)
		resp, _ := login.do("GET", "/auth/login", nil, nil)
		q := e.idp.grant(resp.Header.Get("Location"), editor, nil)
		other := newBrowser(t, e.srv.URL) // another browser: no flow cookie
		resp, _ = other.do("GET", "/auth/callback?"+q.Encode(), nil, nil)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.False(t, other.hasCookie(sessionCookie))
	})
	t.Run("provider error", func(t *testing.T) {
		b := newBrowser(t, e.srv.URL)
		resp, _ := b.do("GET", "/auth/login", nil, nil)
		u, _ := url.Parse(resp.Header.Get("Location"))
		resp, body := b.do("GET", "/auth/callback?error=access_denied&error_description=%3Cscript%3E&state="+u.Query().Get("state"), nil, nil)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		assert.NotContains(t, string(body), "<script>")
	})
	t.Run("code from another PKCE verifier", func(t *testing.T) {
		b := newBrowser(t, e.srv.URL)
		resp, _ := b.do("GET", "/auth/login", nil, nil)
		q := e.idp.grant(resp.Header.Get("Location"), editor, nil)
		e.idp.mu.Lock()
		pc := e.idp.codes[q.Get("code")]
		pc.challenge = "someone-elses-challenge"
		e.idp.codes[q.Get("code")] = pc
		e.idp.mu.Unlock()
		resp, _ = b.do("GET", "/auth/callback?"+q.Encode(), nil, nil)
		assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
		assert.False(t, b.hasCookie(sessionCookie))
	})
}

func TestSignInReplay(t *testing.T) {
	e := newSignInEnv(t, nil)
	b := newBrowser(t, e.srv.URL)
	resp, _ := b.do("GET", "/auth/login", nil, nil)
	q := e.idp.grant(resp.Header.Get("Location"), person("oid-1", "erin", "editor"), nil)
	resp, _ = b.do("GET", "/auth/callback?"+q.Encode(), nil, nil)
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	resp, _ = b.do("POST", "/auth/logout", nil, nil)
	require.Equal(t, http.StatusNoContent, resp.StatusCode)

	// The same callback again: the flow cookie is spent and the code too.
	resp, _ = b.do("GET", "/auth/callback?"+q.Encode(), nil, nil)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.False(t, b.hasCookie(sessionCookie))
}

func TestSignInRedirectTarget(t *testing.T) {
	e := newSignInEnv(t, nil)
	for next, want := range map[string]string{
		"/#/cis/123":            "/#/cis/123",
		"":                      "/",
		"//evil.example":        "/",
		"https://evil.example/": "/",
		"/\\evil.example":       "/",
		"/auth/login":           "/",
	} {
		b := newBrowser(t, e.srv.URL)
		resp := b.signIn(e.idp, person("oid-1", "erin", "reader"), nil, next)
		require.Equal(t, http.StatusSeeOther, resp.StatusCode, next)
		assert.Equal(t, want, resp.Header.Get("Location"), next)
	}
}

func TestSignInCookies(t *testing.T) {
	e := newSignInEnv(t, nil)
	b := newBrowser(t, e.srv.URL)
	resp, _ := b.do("GET", "/auth/login", nil, nil)
	var flow *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "ngcdb_oidc" {
			flow = c
		}
	}
	require.NotNil(t, flow)
	assert.True(t, flow.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, flow.SameSite)
	assert.LessOrEqual(t, flow.MaxAge, 600)
	loc, _ := url.Parse(resp.Header.Get("Location"))
	assert.Equal(t, fakeClientID, loc.Query().Get("client_id"))
	assert.Equal(t, e.srv.URL+"/auth/callback", loc.Query().Get("redirect_uri"))
	assert.Equal(t, "openid profile email", loc.Query().Get("scope"))

	q := e.idp.grant(resp.Header.Get("Location"), person("oid-1", "erin", "reader"), nil)
	resp, _ = b.do("GET", "/auth/callback?"+q.Encode(), nil, nil)
	var sess *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			sess = c
		}
	}
	require.NotNil(t, sess)
	assert.True(t, sess.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, sess.SameSite)
	assert.Equal(t, "/", sess.Path)
	assert.Empty(t, sess.Domain)
	assert.InDelta(t, 8*3600, sess.MaxAge, 5)
	assert.NotContains(t, sess.Value, "erin")

	// With Secure cookies (the default) the names carry __Host- and the attribute.
	e2 := newSignInEnv(t, func(c *api.OIDCConfig) { c.InsecureCookie = false; c.SessionLength = 30 * time.Minute })
	resp, _ = newBrowser(t, e2.srv.URL).do("GET", "/auth/login", nil, nil)
	require.Len(t, resp.Cookies(), 1)
	assert.Equal(t, "__Host-ngcdb_oidc", resp.Cookies()[0].Name)
	assert.True(t, resp.Cookies()[0].Secure)
	assert.Contains(t, resp.Header.Get("Set-Cookie"), "Path=/")
}

func TestSessionLifecycle(t *testing.T) {
	e := newSignInEnv(t, nil)
	ctx := context.Background()
	b := newBrowser(t, e.srv.URL)
	require.Equal(t, http.StatusSeeOther, b.signIn(e.idp, person("oid-1", "erin", "admin"), nil, "").StatusCode)
	get := func() int { r, _ := b.do("GET", "/api/me", nil, nil); return r.StatusCode }
	require.Equal(t, http.StatusOK, get())

	// A person's change is logged as user:<handle>, a token's as token:<name>.
	mk := func(name string, hdr map[string]string) string {
		resp, out := b.do("POST", "/api/tokens", hdr, map[string]any{"name": name, "scopes": []string{"read"}})
		require.Equal(t, http.StatusCreated, resp.StatusCode, string(out))
		var c api.TokenCreated
		require.NoError(t, json.Unmarshal(out, &c))
		return c.ID
	}
	byUser := mk("made-by-user", nil)
	byToken := mk("made-by-token", map[string]string{"Authorization": "Bearer " + token})
	for id, want := range map[string]string{byUser: "user:erin@example.com", byToken: "token:admin"} {
		hist, err := e.st.EntityHistory(ctx, store.EntityAPIToken, id, 5)
		require.NoError(t, err)
		require.Len(t, hist, 1)
		assert.Equal(t, want, hist[0].Actor)
	}

	// A token named like a person stays a token in the log.
	resp, out := b.do("POST", "/api/tokens", map[string]string{"Authorization": "Bearer " + token},
		map[string]any{"name": "user:erin@example.com", "scopes": []string{"read"}})
	require.Equal(t, http.StatusCreated, resp.StatusCode, string(out))

	// An expired session no longer works; so does one at the database's word.
	e.sql(t, `UPDATE session SET expires_at = now() - interval '1 minute'`)
	assert.Equal(t, http.StatusUnauthorized, get())

	b = newBrowser(t, e.srv.URL)
	require.Equal(t, http.StatusSeeOther, b.signIn(e.idp, person("oid-1", "erin", "admin"), nil, "").StatusCode)
	require.Equal(t, http.StatusOK, get())

	// Logout revokes (logged), clears the cookie, and is safe to repeat.
	resp, _ = b.do("POST", "/auth/logout", nil, nil)
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)
	assert.Equal(t, http.StatusUnauthorized, get())
	assert.Equal(t, 1, e.count(t, `SELECT count(*) FROM change_log WHERE entity = 'session' AND actor = 'user:erin@example.com'`))
	resp, _ = b.do("POST", "/auth/logout", nil, nil)
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)

	// A role change shows at the next sign-in; the session keeps what it had.
	b = newBrowser(t, e.srv.URL)
	require.Equal(t, http.StatusSeeOther, b.signIn(e.idp, person("oid-1", "erin", "reader"), nil, "").StatusCode)
	r, _ := b.do("GET", "/api/tokens", nil, nil)
	assert.Equal(t, http.StatusForbidden, r.StatusCode)

	// Sign-ins that change nothing add no change_log rows.
	before := e.count(t, `SELECT count(*) FROM change_log WHERE entity = 'app_user'`)
	b2 := newBrowser(t, e.srv.URL)
	require.Equal(t, http.StatusSeeOther, b2.signIn(e.idp, person("oid-1", "erin", "reader"), nil, "").StatusCode)
	assert.Equal(t, before, e.count(t, `SELECT count(*) FROM change_log WHERE entity = 'app_user'`))
	// Same name, different person: another handle, so no one takes another's name in the log.
	b3 := newBrowser(t, e.srv.URL)
	require.Equal(t, http.StatusSeeOther, b3.signIn(e.idp, person("oid-9", "erin", "editor"), nil, "").StatusCode)
	_, out = b3.do("GET", "/api/me", nil, nil)
	assert.Contains(t, string(out), `"handle": "erin@example.com-2"`)
}

func TestDisabledUser(t *testing.T) {
	e := newSignInEnv(t, nil)
	ctx := context.Background()
	b := newBrowser(t, e.srv.URL)
	require.Equal(t, http.StatusSeeOther, b.signIn(e.idp, person("oid-1", "erin", "editor"), nil, "").StatusCode)
	users, err := e.st.ListUsers(ctx)
	require.NoError(t, err)
	require.Len(t, users, 1)

	_, err = e.st.SetUserDisabled(ctx, store.Actor{Name: "token:admin", Source: "api"}, users[0].ID, true)
	require.NoError(t, err)
	r, _ := b.do("GET", "/api/me", nil, nil)
	assert.Equal(t, http.StatusUnauthorized, r.StatusCode, "an existing session ends at once")

	b = newBrowser(t, e.srv.URL)
	resp := b.signIn(e.idp, person("oid-1", "erin", "editor"), nil, "")
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.False(t, b.hasCookie(sessionCookie))

	_, err = e.st.SetUserDisabled(ctx, store.Actor{Name: "token:admin", Source: "api"}, users[0].ID, false)
	require.NoError(t, err)
	assert.Equal(t, http.StatusSeeOther, b.signIn(e.idp, person("oid-1", "erin", "editor"), nil, "").StatusCode)
}

func TestCrossOriginAndBearer(t *testing.T) {
	e := newSignInEnv(t, nil)
	b := newBrowser(t, e.srv.URL)
	require.Equal(t, http.StatusSeeOther, b.signIn(e.idp, person("oid-1", "erin", "admin"), nil, "").StatusCode)
	body := map[string]any{"name": "t1", "scopes": []string{"read"}}

	for name, hdr := range map[string]map[string]string{
		"other origin":     {"Origin": "https://evil.example"},
		"cross-site fetch": {"Sec-Fetch-Site": "cross-site"},
		"same-site fetch":  {"Sec-Fetch-Site": "same-site"},
	} {
		resp, _ := b.do("POST", "/api/tokens", hdr, body)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, name)
	}
	resp, _ := b.do("POST", "/auth/logout", map[string]string{"Origin": "https://evil.example"}, nil)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "logout is protected too")
	assert.Equal(t, http.StatusOK, func() int { r, _ := b.do("GET", "/api/me", nil, nil); return r.StatusCode }(), "and the session survived")

	resp, out := b.do("POST", "/api/tokens", map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": e.srv.URL}, body)
	assert.Equal(t, http.StatusCreated, resp.StatusCode, string(out))
	// A bearer request is exempt, whatever its origin: a browser never adds one by itself.
	resp, out = b.do("POST", "/api/tokens", map[string]string{"Authorization": "Bearer " + token, "Origin": "https://evil.example"},
		map[string]any{"name": "t2", "scopes": []string{"read"}})
	assert.Equal(t, http.StatusCreated, resp.StatusCode, string(out))

	// A bearer token wins over the cookie: an invalid one is refused beside a good session,
	// and a valid reader token limits an admin session.
	resp, _ = b.do("GET", "/api/me", map[string]string{"Authorization": "Bearer ngcdb_not_a_real_token_value"}, nil)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	reader, err := e.st.IssueToken(context.Background(), store.Actor{Name: "t", Source: "api"},
		store.TokenSpec{Name: "ro", Scopes: []string{"read"}})
	require.NoError(t, err)
	resp, _ = b.do("GET", "/api/tokens", map[string]string{"Authorization": "Bearer " + reader}, nil)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

}

func TestSignInOff(t *testing.T) {
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(context.Background(), token)
	require.NoError(t, err)
	srv := httptest.NewServer(api.New(st, nil)) // no WithOIDC
	t.Cleanup(srv.Close)
	b := newBrowser(t, srv.URL)
	for _, p := range []struct{ m, path string }{{"GET", "/auth/login"}, {"GET", "/auth/callback"}, {"POST", "/auth/logout"}} {
		resp, _ := b.do(p.m, p.path, nil, nil)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, p.path)
	}
	resp, body := b.do("GET", "/auth/config", nil, nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.JSONEq(t, `{"sign_in": false}`, string(body))
	// A session-looking cookie means nothing; bearer tokens work as ever.
	resp, _ = b.do("GET", "/api/me", map[string]string{"Cookie": "ngcdb_session=ngcdb_s_x; __Host-ngcdb_session=ngcdb_s_x"}, nil)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	resp, _ = b.do("GET", "/api/me", map[string]string{"Authorization": "Bearer " + token}, nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

// GET /auth/config tells an anonymous visitor only that sign-in is on, and
// doesn't need the provider.
func TestSignInConfig(t *testing.T) {
	e := newSignInEnv(t, nil)
	e.idp.down.Store(true)
	b := newBrowser(t, e.srv.URL)
	resp, body := b.do("GET", "/auth/config", nil, nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.JSONEq(t, `{"sign_in": true}`, string(body), "the fake provider has no known name")
}

// The page someone was on is a hash, which the redirect must keep as it is.
func TestSignInReturnsToHash(t *testing.T) {
	e := newSignInEnv(t, nil)
	for _, next := range []string{"/#/cis?type=vm&q=a%20b", "/#/", "/#/contexts/a%2Fb"} {
		resp := newBrowser(t, e.srv.URL).signIn(e.idp, person("oid-1", "erin", "reader"), nil, next)
		assert.Equal(t, next, resp.Header.Get("Location"))
	}
}

// An unreachable provider doesn't stop the server or bearer tokens; sign-in
// answers 503 and works once the provider is back (after the retry pause).
func TestProviderDown(t *testing.T) {
	e := newSignInEnv(t, nil)
	e.idp.down.Store(true)
	b := newBrowser(t, e.srv.URL)
	resp, body := b.do("GET", "/auth/login", nil, nil)
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Contains(t, string(body), "API token")
	resp, _ = b.do("GET", "/api/me", map[string]string{"Authorization": "Bearer " + token}, nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	e.idp.down.Store(false)
	time.Sleep(5200 * time.Millisecond) // the retry pause after a failed discovery
	assert.Equal(t, http.StatusSeeOther, b.signIn(e.idp, person("oid-1", "erin", "reader"), nil, "").StatusCode)
}
