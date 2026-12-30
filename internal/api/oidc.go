// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/soupyframe/ngcdb/internal/store"
)

// Sign-in through an OpenID Connect provider: authorization code
// with PKCE, handled here. Only an ID token's claims are used; its signature,
// issuer, audience and expiry are checked by go-oidc, its nonce here.

// App roles, as the provider puts them in the ID token's roles claim, and the
// scopes each gives. Anything else gives no access.
var roleScopes = map[string][]string{
	"reader": {store.ScopeRead},
	"editor": {store.ScopeRead, store.ScopeWrite},
	"admin":  {store.ScopeRead, store.ScopeWrite, store.ScopeAdmin},
}

// roleOrder ranks roles, strongest first.
var roleOrder = []string{"admin", "editor", "reader"}

// scopesForRoles gives the scopes of the strongest known role, and its name.
func scopesForRoles(roles []string) (string, []string) {
	for _, r := range roleOrder {
		if slices.Contains(roles, r) {
			return r, slices.Clone(roleScopes[r])
		}
	}
	return "", nil
}

const (
	flowCookieBase    = "ngcdb_oidc"    // state, nonce and PKCE verifier of one sign-in
	sessionCookieBase = "ngcdb_session" // the session secret
	flowLifetime      = 10 * time.Minute
	discoveryRetry    = 5 * time.Second
	discoveryTimeout  = 10 * time.Second
)

// oidcService is sign-in for one provider. The provider is discovered on
// first use and retried while it is unreachable, so an outage never stops the
// server starting or bearer tokens working.
type oidcService struct {
	cfg *OIDCConfig
	st  *store.Store
	log *slog.Logger
	cop *http.CrossOriginProtection
	// httpClient talks to the provider (nil is http.DefaultClient with a timeout).
	httpClient *http.Client

	mu       sync.Mutex
	provider *oidc.Provider
	failedAt time.Time
	failure  error
}

func newOIDCService(cfg *OIDCConfig, st *store.Store, log *slog.Logger) *oidcService {
	cop := http.NewCrossOriginProtection()
	if err := cop.AddTrustedOrigin(cfg.ExternalURL); err != nil {
		log.Warn("external URL not usable as a trusted origin", "err", err)
	}
	return &oidcService{cfg: cfg, st: st, log: log, cop: cop}
}

func (o *oidcService) client() *http.Client {
	if o.httpClient != nil {
		return o.httpClient
	}
	return &http.Client{Timeout: discoveryTimeout}
}

// discover returns the provider, fetching its metadata if not yet known. After
// a failure it does not try again for discoveryRetry, so a down provider is
// not hit by every sign-in click.
func (o *oidcService) discover(ctx context.Context) (*oidc.Provider, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.provider != nil {
		return o.provider, nil
	}
	if o.failure != nil && time.Since(o.failedAt) < discoveryRetry {
		return nil, o.failure
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, o.client()), discoveryTimeout)
	defer cancel()
	p, err := oidc.NewProvider(ctx, o.cfg.Issuer)
	if err != nil {
		o.failure, o.failedAt = err, time.Now()
		return nil, err
	}
	o.provider, o.failure = p, nil
	return p, nil
}

func (o *oidcService) oauth(p *oidc.Provider) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     o.cfg.ClientID,
		ClientSecret: o.cfg.ClientSecret,
		Endpoint:     p.Endpoint(),
		RedirectURL:  o.cfg.RedirectURL(),
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}
}

// Cookie names: with Secure cookies the __Host- prefix makes browsers insist
// on Secure, no Domain and Path=/, so a sibling subdomain can't plant one.
func (o *oidcService) cookieName(base string) string {
	if o.cfg.Secure() {
		return "__Host-" + base
	}
	return base
}

func (o *oidcService) sessionCookieName() string { return o.cookieName(sessionCookieBase) }

func (o *oidcService) setCookie(w http.ResponseWriter, base, value, path string, maxAge time.Duration) {
	c := &http.Cookie{
		Name:     o.cookieName(base),
		Value:    value,
		Path:     path,
		HttpOnly: true,
		Secure:   o.cfg.Secure(),
		SameSite: http.SameSiteLaxMode,
	}
	if maxAge < 0 {
		c.MaxAge = -1
	} else {
		c.MaxAge = int(maxAge.Seconds())
	}
	http.SetCookie(w, c)
}

// The flow cookie is Path=/ too: __Host- needs it, and it lives ten minutes.
func (o *oidcService) clearFlowCookie(w http.ResponseWriter) {
	o.setCookie(w, flowCookieBase, "", "/", -1)
}

// flow is what a sign-in remembers between /auth/login and /auth/callback.
type flow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"r"`
}

func randomString() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// safeNext returns next if it is a path on this site: it must start with a
// single "/", and hold no backslash, control character or scheme, so that
// "//evil.example", "/\evil.example" and "https://…" fall back to "/".
func safeNext(next string) string {
	if next == "" || next[0] != '/' || len(next) > 2048 {
		return "/"
	}
	if strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") || strings.ContainsAny(next, "\\\r\n\t") {
		return "/"
	}
	for _, r := range next {
		if r < 0x20 || r == 0x7f {
			return "/"
		}
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	// Never bounce a person back into the sign-in endpoints.
	if strings.HasPrefix(u.Path, "/auth/") {
		return "/"
	}
	return next
}

func (o *oidcService) noStore(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
}

var errorPage = template.Must(template.New("err").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign-in failed</title></head>
<body style="font:16px system-ui,sans-serif;max-width:32rem;margin:4rem auto;padding:0 1rem">
<h1 style="font-size:1.25rem">{{.Title}}</h1>
<p>{{.Message}}</p>
<p><a href="/">Back to ngcdb</a>{{if .Retry}} · <a href="/auth/login">Try again</a>{{end}}</p>
</body></html>`))

// fail shows a fixed message. Details of why go to the log only; token
// contents never reach the page.
func (o *oidcService) fail(w http.ResponseWriter, status int, title, message string, retry bool, why error, attrs ...any) {
	if why != nil {
		o.log.Warn("sign-in failed", append([]any{"reason", title, "err", why}, attrs...)...)
	}
	o.noStore(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	w.WriteHeader(status)
	_ = errorPage.Execute(w, map[string]any{"Title": title, "Message": message, "Retry": retry})
}

// SignInInfo is the reply of GET /auth/config: whether people can sign in
// here, and with what. It is all an anonymous visitor learns of the settings.
type SignInInfo struct {
	SignIn   bool   `json:"sign_in"`
	Provider string `json:"provider,omitempty"` // a name for the button, if known
}

// signInInfo is GET /auth/config, served whether or not sign-in is on, so the
// UI can ask before anyone is known. It does not contact the provider.
func (s *Server) signInInfo(w http.ResponseWriter, _ *http.Request) {
	var info SignInInfo
	if s.oidc != nil {
		info = SignInInfo{SignIn: true, Provider: s.oidc.cfg.ProviderName()}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, info)
}

// login is GET /auth/login[?next=/path]: it starts the sign-in.
func (o *oidcService) login(w http.ResponseWriter, r *http.Request) {
	p, err := o.discover(r.Context())
	if err != nil {
		o.fail(w, http.StatusServiceUnavailable, "Sign-in is unavailable",
			"The sign-in provider can't be reached right now. Try again in a moment, or use an API token.", true, err)
		return
	}
	state, err1 := randomString()
	nonce, err2 := randomString()
	if err := errors.Join(err1, err2); err != nil {
		o.fail(w, http.StatusInternalServerError, "Sign-in failed", "Something went wrong on the server.", false, err)
		return
	}
	verifier := oauth2.GenerateVerifier()
	raw, _ := json.Marshal(flow{State: state, Nonce: nonce, Verifier: verifier, Next: safeNext(r.URL.Query().Get("next"))})
	o.setCookie(w, flowCookieBase, base64.RawURLEncoding.EncodeToString(raw), "/", flowLifetime)
	o.noStore(w)
	http.Redirect(w, r, o.oauth(p).AuthCodeURL(state,
		oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce)), http.StatusFound)
}

// claims are the ID token claims we use.
type claims struct {
	Subject           string   `json:"sub"`
	Nonce             string   `json:"nonce"`
	Roles             []string `json:"roles"`
	TenantID          string   `json:"tid"`
	ObjectID          string   `json:"oid"`
	PreferredUsername string   `json:"preferred_username"`
	Name              string   `json:"name"`
	Email             string   `json:"email"`
}

// callback is GET /auth/callback: the provider sends the person back here with
// a code. The flow cookie is consumed first, so a replayed callback finds none.
func (o *oidcService) callback(w http.ResponseWriter, r *http.Request) {
	o.noStore(w)
	fc, err := r.Cookie(o.cookieName(flowCookieBase))
	o.clearFlowCookie(w)
	var f flow
	if err == nil {
		var raw []byte
		if raw, err = base64.RawURLEncoding.DecodeString(fc.Value); err == nil {
			err = json.Unmarshal(raw, &f)
		}
	}
	if err != nil || f.State == "" || f.Nonce == "" || f.Verifier == "" {
		o.fail(w, http.StatusBadRequest, "Sign-in expired",
			"This sign-in link was already used or has expired. Start again.", true, errors.New("no usable flow cookie"))
		return
	}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 {
		o.fail(w, http.StatusBadRequest, "Sign-in failed",
			"The sign-in did not start in this browser. Start again.", true, errors.New("state mismatch"))
		return
	}
	if e := q.Get("error"); e != "" {
		// The provider's own error code (for example access_denied) is short and safe to log.
		o.fail(w, http.StatusForbidden, "Sign-in was not completed",
			"The provider did not sign you in.", true, errors.New("provider error"), "error", truncate(e, 64))
		return
	}
	code := q.Get("code")
	if code == "" {
		o.fail(w, http.StatusBadRequest, "Sign-in failed", "The provider's answer was incomplete. Start again.", true, errors.New("no code"))
		return
	}
	p, err := o.discover(r.Context())
	if err != nil {
		o.fail(w, http.StatusServiceUnavailable, "Sign-in is unavailable",
			"The sign-in provider can't be reached right now. Try again in a moment, or use an API token.", true, err)
		return
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(r.Context(), o.client()), discoveryTimeout)
	defer cancel()
	tok, err := o.oauth(p).Exchange(ctx, code, oauth2.VerifierOption(f.Verifier))
	if err != nil {
		o.fail(w, http.StatusBadGateway, "Sign-in failed", "The provider refused the sign-in. Start again.", true, err)
		return
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		o.fail(w, http.StatusBadGateway, "Sign-in failed", "The provider sent no identity. Start again.", true, errors.New("no id_token"))
		return
	}
	// go-oidc checks the signature, issuer, audience (our client ID) and expiry.
	idt, err := p.Verifier(&oidc.Config{ClientID: o.cfg.ClientID}).Verify(ctx, rawID)
	if err != nil {
		o.fail(w, http.StatusBadGateway, "Sign-in failed", "The identity from the provider could not be verified. Start again.", true, err)
		return
	}
	var c claims
	if err := idt.Claims(&c); err != nil {
		o.fail(w, http.StatusBadGateway, "Sign-in failed", "The identity from the provider could not be read.", true, err)
		return
	}
	if subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(f.Nonce)) != 1 {
		o.fail(w, http.StatusBadRequest, "Sign-in failed", "The sign-in did not start in this browser. Start again.", true, errors.New("nonce mismatch"))
		return
	}
	role, scopes := scopesForRoles(c.Roles)
	if role == "" {
		o.fail(w, http.StatusForbidden, "No access",
			"Your account has no ngcdb role. Ask an administrator to assign you reader, editor or admin.", false,
			errors.New("no known app role"), "subject", truncate(idt.Subject, 64))
		return
	}
	uc := store.UserClaims{Issuer: idt.Issuer, Subject: idt.Subject, Preferred: c.PreferredUsername,
		DisplayName: truncate(c.Name, 200), Email: truncate(c.Email, 200)}
	if c.TenantID != "" && c.ObjectID != "" { // Entra: the object ID is stable across apps, sub is not
		uc.TenantID, uc.ObjectID, uc.Subject = c.TenantID, c.ObjectID, c.ObjectID
	}
	if uc.Subject == "" {
		o.fail(w, http.StatusBadGateway, "Sign-in failed", "The identity from the provider has no subject.", true, errors.New("empty subject"))
		return
	}
	u, err := o.st.UpsertUser(r.Context(), uc)
	if err != nil {
		o.fail(w, http.StatusInternalServerError, "Sign-in failed", "Something went wrong on the server.", false, err)
		return
	}
	setCaller(r.Context(), store.UserActorPrefix+u.Handle)
	if u.Disabled {
		o.fail(w, http.StatusForbidden, "Account disabled", "Your ngcdb account is disabled. Ask an administrator.", false,
			errors.New("disabled user"), "handle", u.Handle)
		return
	}
	secret, sess, err := o.st.CreateSession(r.Context(), u.ID, scopes, o.cfg.SessionLength)
	if err != nil {
		o.fail(w, http.StatusInternalServerError, "Sign-in failed", "Something went wrong on the server.", false, err)
		return
	}
	if _, err := o.st.PurgeSessions(r.Context(), 7*24*time.Hour); err != nil {
		o.log.Warn("purge sessions", "err", err)
	}
	o.setCookie(w, sessionCookieBase, secret, "/", time.Until(sess.ExpiresAt))
	o.log.Info("signed in", "user", u.Handle, "role", role)
	http.Redirect(w, r, safeNext(f.Next), http.StatusSeeOther)
}

// logout is POST /auth/logout: it ends the session the cookie names. Without
// one it still answers 204, so it is safe to call twice.
func (o *oidcService) logout(w http.ResponseWriter, r *http.Request) {
	o.noStore(w)
	if err := o.cop.Check(r); err != nil {
		writeError(w, http.StatusForbidden, "cross-origin request refused", nil)
		return
	}
	if c, err := r.Cookie(o.sessionCookieName()); err == nil && c.Value != "" {
		if sess, err := o.st.LookupSession(r.Context(), c.Value); err == nil {
			a := store.Actor{Name: store.UserActorPrefix + sess.User.Handle, Source: "ui"}
			setCaller(r.Context(), a.Name)
			if _, err := o.st.RevokeSession(r.Context(), a, c.Value); err != nil {
				o.log.Error("revoke session", "err", err)
				writeError(w, http.StatusInternalServerError, "internal error", nil)
				return
			}
		}
	}
	o.setCookie(w, sessionCookieBase, "", "/", -1)
	w.WriteHeader(http.StatusNoContent)
}

// truncate cuts s to at most n characters (whole runes).
func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
