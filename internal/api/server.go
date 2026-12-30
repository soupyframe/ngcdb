// SPDX-License-Identifier: AGPL-3.0-only

// Package api is ngcdb's REST API: stdlib net/http with method + path
// patterns, bearer-token auth, and a JSON error envelope. Handlers are thin:
// validation, schema checks and change logging live in internal/store.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/soupyframe/ngcdb/internal/reconcile"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/telemetry"
	"github.com/soupyframe/ngcdb/internal/version"
)

// maxBody caps request bodies (ingest snapshots are the largest).
const maxBody = 32 << 20

// Server serves the REST API.
type Server struct {
	store  *store.Store
	ingest *reconcile.Processor
	log    *slog.Logger
	mux    *http.ServeMux

	oidc *oidcService // sign-in through an OpenID Connect provider; nil is off

	schemaDir    string        // NGCDB_SCHEMA_DIR; empty disables /api/schema/*
	agentDir     string        // NGCDB_AGENT_DIR; empty serves no agent builds
	failureLease time.Duration // NGCDB_FAILURE_LEASE; 0 is store.DefaultFailureLease
	failureStorm int           // NGCDB_FAILURE_STORM; 0 is store.DefaultFailureStorm, < 0 off
	metrics      http.Handler  // GET /metrics, unauthenticated; nil serves none

	limits Limits      // per-token request rate and body size (limits.go)
	rate   rateLimiter // the request counts behind limits.PerMinute
}

// WithMetrics serves h at GET /metrics without authentication, as
// /healthz is: the server's own metrics for a monitoring system to scrape.
func WithMetrics(h http.Handler) Option {
	return func(s *Server) { s.metrics = h }
}

// Option configures a Server.
type Option func(*Server)

// WithStaleAfterRuns sets how many consecutive snapshot runs must miss a CI
// before ingest marks it stale (reconcile.DefaultStaleAfterRuns if n <= 0).
func WithStaleAfterRuns(n int) Option {
	return func(s *Server) { s.ingest.StaleAfterRuns = n }
}

// WithQuietAfter sets how long a source's last report of a CI keeps it from
// going stale when another source's snapshots miss it; 0 means forever.
func WithQuietAfter(d time.Duration) Option {
	return func(s *Server) {
		if d <= 0 {
			d = -1 // the Processor's 0 is its default
		}
		s.ingest.QuietAfter = d
	}
}

// WithOIDC turns on sign-in: /auth/login, /auth/callback and
// /auth/logout, and session cookies as a second way to authenticate. A nil
// cfg leaves it off. The provider is contacted on first use, not here.
func WithOIDC(cfg *OIDCConfig) Option {
	return func(s *Server) {
		if cfg != nil {
			s.oidc = newOIDCService(cfg, s.store, s.log)
		}
	}
}

// New wires the routes. log may be nil.
func New(st *store.Store, log *slog.Logger, opts ...Option) *Server {
	if log == nil {
		log = slog.Default()
	}
	s := &Server{store: st, ingest: &reconcile.Processor{Store: st}, log: log, mux: http.NewServeMux(), limits: DefaultLimits}
	for _, o := range opts {
		o(s)
	}
	s.routes()
	return s
}

func (s *Server) routes() {
	m := s.mux
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	m.HandleFunc("GET /readyz", s.readyz)
	if s.metrics != nil {
		m.Handle("GET /metrics", s.metrics)
	}
	m.Handle("GET /api/version", s.auth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, version.Get())
	}))

	m.Handle("GET /api/types", s.auth(s.listCITypes))
	m.Handle("POST /api/types", s.auth(s.createCIType))
	m.Handle("GET /api/types/{name}", s.auth(s.getCIType))
	m.Handle("PUT /api/types/{name}", s.auth(s.putCIType))
	m.Handle("DELETE /api/types/{name}", s.auth(s.deleteCIType))
	m.Handle("GET /api/types/{name}/history", s.auth(s.ciTypeHistory))

	m.Handle("GET /api/relationship-types", s.auth(s.listRelTypes))
	m.Handle("POST /api/relationship-types", s.auth(s.createRelType))
	m.Handle("GET /api/relationship-types/{name}", s.auth(s.getRelType))
	m.Handle("PUT /api/relationship-types/{name}", s.auth(s.putRelType))
	m.Handle("DELETE /api/relationship-types/{name}", s.auth(s.deleteRelType))

	m.Handle("GET /api/cis", s.auth(s.listCIs))
	m.Handle("POST /api/cis", s.auth(s.createCI))
	m.Handle("PATCH /api/cis", s.auth(s.patchCIs))
	m.Handle("GET /api/cis/{id}", s.auth(s.getCI))
	m.Handle("PATCH /api/cis/{id}", s.auth(s.patchCI))
	m.Handle("DELETE /api/cis/{id}", s.auth(s.retireCI))
	m.Handle("POST /api/cis/{id}/attributes", s.auth(s.setAttributes))
	m.Handle("PUT /api/cis/{id}/attributes/{key}", s.auth(s.putAttribute))
	m.Handle("DELETE /api/cis/{id}/attributes/{key}", s.auth(s.deleteAttribute))
	m.Handle("GET /api/cis/{id}/history", s.auth(s.ciHistory))
	m.Handle("GET /api/cis/{id}/relationships", s.auth(s.ciRelationships))
	m.Handle("GET /api/cis/{id}/packages", s.auth(s.ciPackages))
	m.Handle("GET /api/packages", s.auth(s.listPackages))
	m.Handle("GET /api/package-names", s.auth(s.listPackageNames))

	m.Handle("GET /api/relationships", s.auth(s.listRelationships))
	m.Handle("POST /api/relationships", s.auth(s.createRelationship))
	m.Handle("GET /api/relationships/{id}", s.auth(s.getRelationship))
	m.Handle("PATCH /api/relationships/{id}", s.auth(s.patchRelationship))
	m.Handle("DELETE /api/relationships/{id}", s.auth(s.deleteRelationship))

	m.Handle("POST /api/ingest/{source}", s.authorize(allowIngest, s.postIngest))
	m.Handle("POST /api/enrol", s.authorize(allowEnrol, s.postEnrol))
	m.Handle("GET /api/ingest-runs", s.auth(s.listIngestRuns))
	m.Handle("GET /api/ingest-runs/{id}", s.auth(s.getIngestRun))

	s.configRoutes()        // config.go: config contexts, rendered config, inventory
	s.ipamRoutes()          // ipam.go: VLANs, prefixes, address records, resolve
	s.schemaRoutes()        // schemadir.go: preview and apply the schema directory
	s.policyRoutes()        // policy.go: compliance policies and results
	s.graphRoutes()         // graph.go: impact and paths
	s.failureRoutes()       // failures.go: failures a monitoring system reports
	s.seenRoutes()          // seen.go: addresses the network sweep saw responding
	s.tokenRoutes()         // tokens.go: API tokens, and who is asking
	s.userRoutes()          // users.go: the people who sign in
	s.agentRoutes()         // agent.go: ngcdb-agent builds for hosts to fetch
	s.auditRoutes()         // auditlog.go: every change, newest first
	s.knownErrorRoutes()    // knownerrors.go: known errors and the CIs they affect
	s.changeRequestRoutes() // changerequests.go: change requests, their CIs and lifecycle
	s.proposalRoutes()      // proposals.go: placement proposals and dismissals
	s.mcpRoutes()           // mcp.go: the read-only MCP tools at /mcp
	m.HandleFunc("GET /auth/config", s.signInInfo)
	if s.oidc != nil {
		m.HandleFunc("GET /auth/login", s.oidc.login)
		m.HandleFunc("GET /auth/callback", s.oidc.callback)
		m.HandleFunc("POST /auth/logout", s.oidc.logout)
	}
}

// tracer makes the server's spans; a no-op until telemetry.Setup installs
// a tracer provider.
var tracer = otel.Tracer(telemetry.Scope)

// ServeHTTP serves a request in a span of its own (continuing the caller's
// trace if it sent a traceparent header), then records its duration by
// route and logs it, with who made it and from where (accesslog.go).
// Probes and metric scrapes are served bare.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/healthz" || path == "/readyz" || path == "/metrics" {
		s.mux.ServeHTTP(w, r)
		return
	}
	start := time.Now()
	ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	ctx, span := tracer.Start(ctx, r.Method, trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String("http.request.method", r.Method),
		attribute.String("url.path", path),
		attribute.String("user_agent.original", r.UserAgent()),
	))
	defer span.End()
	ctx, queries := telemetry.WithQueryStats(ctx)
	from := &caller{}
	ctx = context.WithValue(ctx, callerKey{}, from)
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	r.Body = http.MaxBytesReader(sw, r.Body, maxBody)
	routed := unversioned(r.WithContext(ctx))
	s.mux.ServeHTTP(sw, routed) // sets routed.Pattern
	dur := time.Since(start)

	// The pattern without its method is the route: "/api/cis/{id}".
	route := routed.Pattern
	if _, p, ok := strings.Cut(route, " "); ok {
		route = p
	}
	if route != "" {
		span.SetName(r.Method + " " + route)
		span.SetAttributes(attribute.String("http.route", route))
	}
	span.SetAttributes(attribute.Int("http.response.status_code", sw.status))
	if span.IsRecording() && queries.Count() > 0 {
		// Only slow statements have spans; these say what the rest cost.
		span.SetAttributes(
			attribute.Int64("ngcdb.db.statements", queries.Count()),
			attribute.Float64("ngcdb.db.duration", queries.Duration().Seconds()),
		)
	}
	if sw.err != nil {
		span.RecordError(sw.err)
	}
	if sw.status >= 500 {
		span.SetStatus(codes.Error, http.StatusText(sw.status))
	}
	telemetry.RecordRequest(ctx, r.Method, route, sw.status, dur)
	s.log.LogAttrs(ctx, slog.LevelInfo, "http", append([]slog.Attr{
		slog.String("method", r.Method), slog.String("path", path),
		slog.Int("status", sw.status), slog.Int64("dur_ms", dur.Milliseconds()),
	}, callerAttrs(r, from)...)...)
}

// APIVersion is the version prefix of the REST API: /api/v1/… is the
// contract (docs/api-contract.md), and /api/… is a permanent alias of it.
const APIVersion = "v1"

// unversioned serves /api/v1/… with the routes registered as /api/…, so
// both paths reach the same handlers and auth rules. A later /api/v2
// would be registered under its own prefix beside them.
func unversioned(r *http.Request) *http.Request {
	const prefix = "/api/" + APIVersion
	strip := func(p string) (string, bool) {
		if p == prefix {
			return "/api", true
		}
		if rest, ok := strings.CutPrefix(p, prefix+"/"); ok {
			return "/api/" + rest, true
		}
		return p, false
	}
	p, ok := strip(r.URL.Path)
	if !ok {
		return r
	}
	r2 := new(http.Request)
	*r2 = *r
	u := *r.URL
	u.Path = p
	if u.RawPath != "" {
		u.RawPath, _ = strip(u.RawPath)
	}
	r2.URL = &u
	return r2
}

type statusWriter struct {
	http.ResponseWriter
	status int
	err    error // an internal error a handler answered 500 for (serverError)
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the connection's deadlines.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database unreachable", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

type ctxKey struct{}

// auth requires a bearer token with the read scope for GET and the write
// scope for anything else, and puts the token in the request context.
// Ingest and enrolment tokens have neither, so they are refused here.
func (s *Server) auth(next http.HandlerFunc) http.Handler {
	return s.authorize(allowReadWrite, next)
}

// allowReadWrite is auth's rule: read for GET and HEAD, write otherwise.
func allowReadWrite(tok store.Token, r *http.Request) string {
	need := store.ScopeWrite
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		need = store.ScopeRead
	}
	if tok.HasScope(need) {
		return ""
	}
	switch {
	case tok.HasScope(store.ScopeIngest) && tok.Grant != nil:
		return "an ingest token can only POST /api/ingest/" + tok.Grant.Source + " (and scan what its host is assigned)"
	case tok.HasScope(store.ScopeCollect) && tok.Grant != nil:
		return "a collect token can only POST /api/ingest/{source} and PUT /api/managed-prefixes/{source}, for the source " + strings.Join(tok.Grant.Sources(), " or ")
	case tok.HasScope(store.ScopeEnrol):
		return "an enrol token can only POST /api/enrol"
	case tok.HasScope(store.ScopeReport) && tok.Grant != nil:
		return "a report token can only report to /api/failures/" + tok.Grant.Source + " and ask GET /api/impact"
	case tok.HasScope(store.ScopeScan) && tok.Grant != nil:
		return "a scan token can only report to /api/seen-addresses/" + tok.Grant.Source + " and list GET /api/prefixes"
	}
	return fmt.Sprintf("token lacks the %q scope", need)
}

// allowIngest lets write tokens send any source, and an ingest or collect
// token its own source; postIngest checks the rest of the grant.
func allowIngest(tok store.Token, r *http.Request) string {
	if (tok.HasScope(store.ScopeIngest) || tok.HasScope(store.ScopeCollect)) && tok.Grant != nil {
		return ownSource(tok, r)
	}
	return allowReadWrite(tok, r)
}

// allowCollect lets write tokens write for any source, and a collect token
// for its own.
func allowCollect(tok store.Token, r *http.Request) string {
	if tok.HasScope(store.ScopeCollect) && tok.Grant != nil {
		return ownSource(tok, r)
	}
	return allowReadWrite(tok, r)
}

// ownSource refuses a path's {source} that isn't one of the token's.
func ownSource(tok store.Token, r *http.Request) string {
	return tok.Grant.CheckSource(r.PathValue("source"))
}

// allowEnrol takes enrolment tokens only.
func allowEnrol(tok store.Token, _ *http.Request) string {
	if tok.HasScope(store.ScopeEnrol) && tok.Grant != nil {
		return ""
	}
	return fmt.Sprintf("enrolment needs an %q token", store.ScopeEnrol)
}

// userKey holds the signed-in person (store.Session) of a cookie-authenticated
// request; ctxKey holds the Token the allow rules see, which for a person is
// their session's scopes under their handle.
type userKey struct{}

// authorize requires a valid bearer token or session cookie that allow accepts
// (allow returns why not, or ""), and puts the token (for a session, one made
// from it) in the request context. A bearer token wins if both are sent, so an
// invalid one is refused even beside a good cookie. Unsafe methods on a
// session need to pass cross-origin protection; bearer requests are exempt,
// since a browser never adds a bearer token by itself. The token's or
// person's rate and body limits (limits.go) apply before allow, so a
// runaway client is slowed whatever it asks for.
func (s *Server) authorize(allow func(store.Token, *http.Request) string, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var tok store.Token
		key := ""
		if plain, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && plain != "" {
			var err error
			tok, err = s.store.LookupToken(ctx, strings.TrimSpace(plain))
			if errors.Is(err, store.ErrBadToken) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="ngcdb", error="invalid_token"`)
				writeError(w, http.StatusUnauthorized, "invalid token", nil)
				return
			}
			if err != nil {
				s.serverError(w, err)
				return
			}
			key = "token:" + tok.ID
			setCaller(ctx, store.TokenActorPrefix+tok.Name)
		} else {
			sess, ok, err := s.sessionFrom(r)
			if err != nil {
				s.serverError(w, err)
				return
			}
			if !ok {
				w.Header().Set("WWW-Authenticate", `Bearer realm="ngcdb"`)
				writeError(w, http.StatusUnauthorized, "missing bearer token", nil)
				return
			}
			setCaller(ctx, store.UserActorPrefix+sess.User.Handle)
			if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
				if err := s.oidc.cop.Check(r); err != nil {
					writeError(w, http.StatusForbidden, "cross-origin request refused", nil)
					return
				}
			}
			tok = store.Token{ID: sess.User.ID, Name: sess.User.Handle, Scopes: sess.Scopes,
				CreatedAt: sess.CreatedAt, ExpiresAt: &sess.ExpiresAt}
			ctx = context.WithValue(ctx, userKey{}, sess)
			key = "user:" + sess.User.ID
		}
		if !s.limit(w, r, key, isHostToken(tok)) {
			return
		}
		if why := allow(tok, r); why != "" {
			writeError(w, http.StatusForbidden, why, nil)
			return
		}
		next(w, r.WithContext(context.WithValue(ctx, ctxKey{}, tok)))
	})
}

// sessionFrom finds the session named by the request's cookie. It reports
// false, with no error, if sign-in is off or there is no live session.
func (s *Server) sessionFrom(r *http.Request) (store.Session, bool, error) {
	if s.oidc == nil {
		return store.Session{}, false, nil
	}
	c, err := r.Cookie(s.oidc.sessionCookieName())
	if err != nil || c.Value == "" {
		return store.Session{}, false, nil
	}
	sess, err := s.store.LookupSession(r.Context(), c.Value)
	if errors.Is(err, store.ErrBadSession) {
		return store.Session{}, false, nil
	}
	return sess, err == nil, err
}

// actor builds the change_log actor from the request's principal and a source
// (default "api"): "user:<handle>" for a signed-in person, "token:<name>" for
// a token. Handles are unique and limited to [A-Za-z0-9._@+-], fixed at first
// sign-in (store.AppUser), so a person can neither take another's name nor,
// with the prefix, a token's.
func actor(r *http.Request, source string) (store.Actor, error) {
	if source == "" {
		source = "api"
	}
	if !reconcile.SourcePattern.MatchString(source) {
		return store.Actor{}, schema.Problems{fmt.Sprintf("source %q must match %s", source, reconcile.SourcePattern)}
	}
	if sess, ok := r.Context().Value(userKey{}).(store.Session); ok {
		return store.Actor{Name: store.UserActorPrefix + sess.User.Handle, Source: source}, nil
	}
	tok, _ := r.Context().Value(ctxKey{}).(store.Token)
	return store.Actor{Name: store.TokenActorPrefix + tok.Name, Source: source}, nil
}

type errorBody struct {
	Error   string   `json:"error"`
	Details []string `json:"details,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string, details []string) {
	writeJSON(w, status, errorBody{Error: msg, Details: details})
}

func (s *Server) serverError(w http.ResponseWriter, err error) {
	s.log.Error("internal error", "err", err)
	if sw, ok := w.(*statusWriter); ok {
		sw.err = err // ServeHTTP records it on the request's span
	}
	writeError(w, http.StatusInternalServerError, "internal error", nil)
}

// fail maps store and schema errors to HTTP responses.
func (s *Server) fail(w http.ResponseWriter, err error) {
	if p, ok := schema.AsProblems(err); ok {
		writeError(w, http.StatusUnprocessableEntity, "validation failed", p)
		return
	}
	var mbe *http.MaxBytesError
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found", nil)
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, err.Error(), nil)
	case errors.Is(err, store.ErrForbidden):
		writeError(w, http.StatusForbidden, err.Error(), nil)
	case errors.As(err, &mbe):
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large", nil)
	default:
		s.serverError(w, err)
	}
}

// decode reads a JSON body into v, rejecting unknown fields.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large", nil)
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error(), nil)
		return false
	}
	return true
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// pathID returns the {id} path value, answering 404 if it isn't a UUID.
func pathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) {
		writeError(w, http.StatusNotFound, "not found", nil)
		return "", false
	}
	return strings.ToLower(id), true
}

func queryInt(r *http.Request, key string, def int) int {
	if v, err := strconv.Atoi(r.URL.Query().Get(key)); err == nil {
		return v
	}
	return def
}
