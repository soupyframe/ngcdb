// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// tokenRoutes manages API tokens. Everything but /api/me needs
// the admin scope, reads included: a token's history and grants say who may
// do what.
func (s *Server) tokenRoutes() {
	m := s.mux
	m.Handle("GET /api/me", s.authorize(allowAny, s.getMe))
	m.Handle("GET /api/tokens", s.authorize(allowAdmin, s.listTokens))
	m.Handle("POST /api/tokens", s.authorize(allowAdmin, s.createToken))
	m.Handle("GET /api/tokens/{id}", s.authorize(allowAdmin, s.getToken))
	m.Handle("DELETE /api/tokens/{id}", s.authorize(allowAdmin, s.revokeToken))
	m.Handle("GET /api/tokens/{id}/history", s.authorize(allowAdmin, s.entityHistory(store.EntityAPIToken)))
}

// allowAny takes every valid token.
func allowAny(store.Token, *http.Request) string { return "" }

// allowAdmin takes tokens with the admin scope only.
func allowAdmin(tok store.Token, _ *http.Request) string {
	if tok.HasScope(store.ScopeAdmin) {
		return ""
	}
	return fmt.Sprintf("managing tokens and people needs the %q scope", store.ScopeAdmin)
}

// Me is the reply of GET /api/me: the token or session asking, so a client
// knows what it may do. Kind says which ("token" or "user"); for a person ID
// is their user ID, Name their handle (the name in change_log is user:<name>),
// ExpiresAt their session's end, and User and Role are set.
type Me struct {
	store.Token
	Kind string         `json:"kind"`
	Role string         `json:"role,omitempty"`
	User *store.AppUser `json:"user,omitempty"`
}

// getMe answers for both kinds of caller. Every valid one may ask.
func (s *Server) getMe(w http.ResponseWriter, r *http.Request) {
	tok, _ := r.Context().Value(ctxKey{}).(store.Token)
	me := Me{Token: tok, Kind: "token"}
	if sess, ok := r.Context().Value(userKey{}).(store.Session); ok {
		me.Kind = "user"
		me.Role, _ = scopesForRoles([]string{roleOfScopes(sess.Scopes)})
		me.User = &sess.User
	}
	writeJSON(w, http.StatusOK, me)
}

// roleOfScopes is the role whose scopes these are.
func roleOfScopes(scopes []string) string {
	for _, r := range roleOrder {
		if slices.Equal(roleScopes[r], scopes) {
			return r
		}
	}
	return ""
}

// listTokens is GET /api/tokens[?revoked=true]: tokens that are not revoked
// (expired ones included), or all of them. Secrets are never listed.
func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var problems schema.Problems
	for k := range q {
		if k != "revoked" {
			problems = append(problems, fmt.Sprintf("unknown parameter %q", k))
		}
	}
	if v := q.Get("revoked"); v != "" && v != "true" && v != "false" {
		problems = append(problems, "revoked must be true or false")
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		s.fail(w, problems)
		return
	}
	out, err := s.store.ListTokens(r.Context(), q.Get("revoked") == "true")
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// TokenRequest is the body of POST /api/tokens.
type TokenRequest struct {
	Name string `json:"name"`
	// Scopes: read and/or write, admin (which adds both), or exactly one of
	// ingest, collect, enrol, report and scan. Required here, unlike on the CLI.
	Scopes    []string     `json:"scopes"`
	Grant     *store.Grant `json:"grant,omitempty"`
	ExpiresAt *time.Time   `json:"expires_at,omitempty"`
	Source    string       `json:"source,omitempty"` // of the change (default api)
}

// TokenCreated is the reply to POST /api/tokens. Secret is shown this once.
type TokenCreated struct {
	store.TokenInfo
	Secret string `json:"secret"`
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	var req TokenRequest
	if !decode(w, r, &req) {
		return
	}
	a, err := actor(r, req.Source)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(req.Scopes) == 0 {
		s.fail(w, schema.Problems{"scopes: at least one is required"})
		return
	}
	secret, tok, err := s.store.NewToken(r.Context(), a, store.TokenSpec{
		Name: strings.TrimSpace(req.Name), Scopes: req.Scopes, Grant: req.Grant, ExpiresAt: req.ExpiresAt,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, TokenCreated{TokenInfo: tok, Secret: secret})
}

func (s *Server) getToken(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	tok, err := s.store.GetToken(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tok)
}

// revokeToken answers with the revoked token (its row stays): 404 if it is
// unknown or already revoked, 409 if it is the last active admin token.
func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a, err := actor(r, r.URL.Query().Get("source"))
	if err != nil {
		s.fail(w, err)
		return
	}
	tok, err := s.store.RevokeTokenKeepAdmin(r.Context(), a, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tok)
}
