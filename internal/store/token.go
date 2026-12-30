// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// Token scopes. read and write are for people, admin for the people who
// manage tokens. The others are narrow, for programs: each is a token's only
// scope and comes with a Grant. ingest and enrol are for a token on every
// host, collect for a collector that reads many.
const (
	ScopeRead  = "read"
	ScopeWrite = "write"
	// ScopeAdmin allows managing tokens (/api/tokens). It includes read and
	// write; write alone doesn't manage tokens, so that a leaked write
	// token can't issue others.
	ScopeAdmin = "admin"
	// ScopeIngest allows POST /api/ingest/{source} only, within the Grant.
	ScopeIngest = "ingest"
	// ScopeCollect is for a collector: it may send the Grant's source for
	// any ingest scope (POST /api/ingest/{source}), such as each cluster or
	// subscription it reads, and that source's managed prefixes (PUT
	// /api/managed-prefixes/{source}), nothing else. A write token could
	// also change intended values and config contexts, which reach every
	// host through Ansible.
	ScopeCollect = "collect"
	// ScopeEnrol allows POST /api/enrol only, which issues an ingest token
	// for one host with the Grant's source and types.
	ScopeEnrol = "enrol"
	// ScopeReport is for a monitoring system: it may report
	// failures for the Grant's source (POST and PUT
	// /api/failures/{source}) and ask for impact (GET /api/impact), nothing
	// else. Its Grant has a source only.
	ScopeReport = "report"
	// ScopeScan is for a network scanner: it may report the
	// addresses responding in prefixes flagged for scanning, for the Grant's
	// source (POST /api/seen-addresses/{source}), and list those prefixes
	// (GET /api/prefixes), nothing else. Its Grant has a source only.
	ScopeScan = "scan"
)

// EnrolScopeKey is the ingest scope key an enrolled host's token is bound
// to: {"host": <host>}.
const EnrolScopeKey = "host"

// HostPattern is the shape of a host name given to enrolment: an agent ID or
// FQDN, safe to put in a token name and a shell command.
var HostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// TokenPrefix starts every API token, so leaked tokens are easy to grep for.
const TokenPrefix = "ngcdb_"

// Token is an API token's metadata (never the secret).
type Token struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Scopes    []string   `json:"scopes"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// Grant is set for ingest and enrolment tokens.
	Grant *Grant `json:"grant,omitempty"`
}

// HasScope reports whether t carries scope.
func (t Token) HasScope(scope string) bool { return slices.Contains(t.Scopes, scope) }

// Grant is what a narrow token may send: one source, item types from a list
// (a collect token without one: any type), and (ingest tokens only) exactly
// one scope.
type Grant struct {
	Source string `json:"source"`
	// MoreSources are the other sources a collect token may send: the
	// Proxmox collector sends backups as a source of their own.
	MoreSources []string          `json:"more_sources,omitempty"`
	Scope       map[string]string `json:"scope,omitempty"`
	Types       []string          `json:"types"`
}

// Sources lists every source the grant covers, Source first.
func (g Grant) Sources() []string { return append([]string{g.Source}, g.MoreSources...) }

// CheckSource says why source falls outside the grant, or "".
func (g Grant) CheckSource(source string) string {
	if slices.Contains(g.Sources(), source) {
		return ""
	}
	return fmt.Sprintf("token may only send source %s, not %q", quoteList(g.Sources()), source)
}

func quoteList(list []string) string {
	q := make([]string, len(list))
	for i, s := range list {
		q[i] = strconv.Quote(s)
	}
	return strings.Join(q, " or ")
}

// Check lists why an ingest request with this source, scope and item types
// falls outside the grant; none means it is allowed. A grant without a scope
// or types (a collect token's) allows any.
func (g Grant) Check(source string, scope map[string]string, itemTypes []string) []string {
	var problems []string
	if why := g.CheckSource(source); why != "" {
		problems = append(problems, why)
	}
	if len(g.Scope) > 0 && !maps.Equal(scope, g.Scope) {
		want, _ := json.Marshal(g.Scope)
		got, _ := json.Marshal(scope)
		problems = append(problems, fmt.Sprintf("token may only send scope %s, not %s", want, got))
	}
	seen := map[string]bool{}
	for _, t := range itemTypes {
		if len(g.Types) > 0 && !seen[t] && !slices.Contains(g.Types, t) {
			problems = append(problems, fmt.Sprintf("token may not send items of type %q (allowed: %s)", t, strings.Join(g.Types, ", ")))
		}
		seen[t] = true
	}
	return problems
}

func hashToken(plain string) []byte {
	h := sha256.Sum256([]byte(plain))
	return h[:]
}

// NewTokenSecret returns a fresh random token string.
func NewTokenSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return TokenPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// CreateToken stores a token with the given name and scopes (read, write
// and admin; none means read and write). If plain is empty a random secret is generated.
// It returns the secret, which is never stored or shown again.
func (s *Store) CreateToken(ctx context.Context, a Actor, name, plain string, scopes []string) (string, error) {
	return s.IssueToken(ctx, a, TokenSpec{Name: name, Plain: plain, Scopes: scopes})
}

// TokenSpec describes a token to create.
type TokenSpec struct {
	Name string
	// Plain is the secret; empty generates a random one.
	Plain string
	// Scopes: read and/or write (none means both), admin (which adds read
	// and write), or exactly one of ingest, collect, enrol, report and scan.
	Scopes []string
	// Grant is required for ingest (with a scope), enrol (without one),
	// collect (without one; types optional), report and scan (a source
	// only), and refused otherwise.
	Grant *Grant
	// ExpiresAt, if set, must be in the future.
	ExpiresAt *time.Time
}

// IssueToken stores a token and returns its secret, which is never stored
// or shown again. Every item type in a grant must be a CI type.
func (s *Store) IssueToken(ctx context.Context, a Actor, spec TokenSpec) (string, error) {
	plain, _, err := s.issueToken(ctx, a, spec)
	return plain, err
}

// NewToken is IssueToken for the API: it also returns the token as listed.
// An admin token made this way must expire, since it is a person's; the
// server's own CLI may make one that doesn't (the way back in).
func (s *Store) NewToken(ctx context.Context, a Actor, spec TokenSpec) (string, TokenInfo, error) {
	if slices.Contains(spec.Scopes, ScopeAdmin) && spec.ExpiresAt == nil {
		return "", TokenInfo{}, schema.Problems{"expires_at: an admin token must expire"}
	}
	plain, id, err := s.issueToken(ctx, a, spec)
	if err != nil {
		return "", TokenInfo{}, err
	}
	t, err := s.GetToken(ctx, id)
	return plain, t, err
}

func (s *Store) issueToken(ctx context.Context, a Actor, spec TokenSpec) (plain, id string, err error) {
	if err := spec.normalize(time.Now()); err != nil {
		return "", "", err
	}
	plain = spec.Plain
	if plain == "" {
		if plain, err = NewTokenSecret(); err != nil {
			return "", "", err
		}
	}
	if len(plain) < 20 {
		return "", "", schema.Problems{"token must be at least 20 characters"}
	}
	var source, more, types any
	var scope []byte
	diff := []FieldDiff{
		{Field: "name", New: jsonValue(spec.Name)},
		{Field: "scopes", New: jsonValue(spec.Scopes)},
	}
	if g := spec.Grant; g != nil {
		source, types = g.Source, g.Types
		if len(g.MoreSources) > 0 {
			more = g.MoreSources
		}
		if g.Scope != nil {
			scope, _ = json.Marshal(g.Scope)
		}
		diff = append(diff, FieldDiff{Field: "grant", New: jsonValue(g)})
	}
	if spec.ExpiresAt != nil {
		diff = append(diff, FieldDiff{Field: "expires_at", New: jsonValue(spec.ExpiresAt)})
	}
	if spec.Grant != nil && spec.Grant.Types == nil {
		types = nil // a report token, or a collect token for every type: no types column
	}
	err = s.InTx(ctx, func(tx *Store) error {
		if spec.Grant != nil && len(spec.Grant.Types) > 0 {
			if err := tx.checkTypesExist(ctx, spec.Grant.Types); err != nil {
				return err
			}
		}
		if err := tx.db.QueryRow(ctx,
			`INSERT INTO api_token (name, token_hash, scopes, expires_at, ingest_source, ingest_scope, ingest_types, ingest_more_sources)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
			spec.Name, hashToken(plain), spec.Scopes, spec.ExpiresAt, source, scope, types, more).Scan(&id); err != nil {
			return mapPgError(err)
		}
		return tx.logChange(ctx, a, EntityAPIToken, id, OpCreate, nil, diff)
	})
	if err != nil {
		return "", "", err
	}
	return plain, id, nil
}

// maxTokenName is the longest token name, in characters: a source, a colon
// and the longest host name enrolment takes fit.
const maxTokenName = 200

// narrowScopes are the scopes that come alone and with a Grant.
var narrowScopes = []string{ScopeIngest, ScopeCollect, ScopeEnrol, ScopeReport, ScopeScan}

// normalize checks the spec and fills in defaults: read and write when no
// scope is given or with admin, and a grant's types sorted without duplicates.
func (spec *TokenSpec) normalize(now time.Time) error {
	if spec.Name == "" {
		return schema.Problems{"name: required"}
	}
	if utf8.RuneCountInString(spec.Name) > maxTokenName || strings.TrimSpace(spec.Name) != spec.Name ||
		strings.ContainsFunc(spec.Name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return schema.Problems{fmt.Sprintf("name: at most %d printable characters, with no space at either end", maxTokenName)}
	}
	if spec.ExpiresAt != nil && !spec.ExpiresAt.After(now) {
		return schema.Problems{"expires_at: expiry must be in the future"}
	}
	narrow := slices.ContainsFunc(spec.Scopes, func(sc string) bool {
		return slices.Contains(narrowScopes, sc)
	})
	if !narrow {
		for _, sc := range spec.Scopes {
			if sc != ScopeRead && sc != ScopeWrite && sc != ScopeAdmin {
				return schema.Problems{fmt.Sprintf("unknown scope %q (want %q, %q, %q or one of %s)", sc, ScopeRead, ScopeWrite, ScopeAdmin, strings.Join(narrowScopes, ", "))}
			}
		}
		switch {
		case slices.Contains(spec.Scopes, ScopeAdmin):
			spec.Scopes = []string{ScopeRead, ScopeWrite, ScopeAdmin}
		case len(spec.Scopes) == 0:
			spec.Scopes = []string{ScopeRead, ScopeWrite}
		}
		if spec.Grant != nil {
			return schema.Problems{fmt.Sprintf("only tokens with one of the scopes %s have a source", strings.Join(narrowScopes, ", "))}
		}
		return nil
	}
	if len(spec.Scopes) != 1 {
		return schema.Problems{fmt.Sprintf("%s: each must be a token's only scope", strings.Join(narrowScopes, ", "))}
	}
	g := spec.Grant
	if sc := spec.Scopes[0]; sc == ScopeReport || sc == ScopeScan {
		example := "the NMS's name, for example zabbix"
		if sc == ScopeScan {
			example = "the scanner's name, for example ping"
		}
		switch {
		case g == nil || g.Source == "":
			return schema.Problems{fmt.Sprintf("a %q token needs a source (%s)", sc, example)}
		case !schema.SourcePattern.MatchString(g.Source):
			return schema.Problems{fmt.Sprintf("source %q must match %s", g.Source, schema.SourcePattern)}
		case len(g.Types) > 0 || len(g.Scope) > 0 || len(g.MoreSources) > 0:
			return schema.Problems{fmt.Sprintf("a %q token has one source only, no scope or types", sc)}
		}
		spec.Grant = &Grant{Source: g.Source}
		return nil
	}
	if g != nil && len(g.MoreSources) > 0 && spec.Scopes[0] != ScopeCollect {
		return schema.Problems{fmt.Sprintf("a %q token has one source", spec.Scopes[0])}
	}
	if g == nil && spec.Scopes[0] == ScopeCollect {
		return schema.Problems{"a \"collect\" token needs a source (the collector's, for example proxmox)"}
	}
	if g == nil {
		return schema.Problems{fmt.Sprintf("a %q token needs a source and item types", spec.Scopes[0])}
	}
	var problems schema.Problems
	for _, src := range g.Sources() {
		if !schema.SourcePattern.MatchString(src) {
			problems = append(problems, fmt.Sprintf("source %q must match %s", src, schema.SourcePattern))
		}
	}
	more := slices.DeleteFunc(slices.Clone(g.MoreSources), func(src string) bool { return src == g.Source })
	slices.Sort(more)
	more = slices.Compact(more)
	if len(g.Types) == 0 && spec.Scopes[0] != ScopeCollect {
		problems = append(problems, "at least one item type is required")
	}
	types := slices.Clone(g.Types)
	slices.Sort(types)
	types = slices.Compact(types)
	for _, t := range types {
		if !schema.NamePattern.MatchString(t) {
			problems = append(problems, fmt.Sprintf("item type %q must match %s", t, schema.NamePattern))
		}
	}
	switch spec.Scopes[0] {
	case ScopeIngest:
		if len(g.Scope) == 0 {
			problems = append(problems, "an ingest token needs a scope (for example host=app01)")
		}
		for k, v := range g.Scope {
			if k == "" || v == "" {
				problems = append(problems, "scope keys and values must not be empty")
				break
			}
		}
	case ScopeCollect:
		if len(g.Scope) > 0 {
			problems = append(problems, fmt.Sprintf("a collect token sends any scope of its source: for a single one, use an %q token", ScopeIngest))
		}
		if len(types) == 0 {
			types = nil // every type
		}
	case ScopeEnrol:
		if len(g.Scope) > 0 {
			problems = append(problems, fmt.Sprintf("an enrol token has no scope: each host's token gets {%q: <host>}", EnrolScopeKey))
		}
	}
	if len(problems) > 0 {
		return problems
	}
	spec.Grant = &Grant{Source: g.Source, MoreSources: more, Scope: maps.Clone(g.Scope), Types: types}
	return nil
}

// checkTypesExist refuses item types that are not CI types.
func (s *Store) checkTypesExist(ctx context.Context, types []string) error {
	var missing []string
	if err := s.db.QueryRow(ctx,
		`SELECT coalesce(array_agg(t ORDER BY t), '{}') FROM unnest($1::text[]) t
		  WHERE NOT EXISTS (SELECT 1 FROM ci_type WHERE name = t)`, types).Scan(&missing); err != nil {
		return err
	}
	if len(missing) > 0 {
		return schema.Problems{fmt.Sprintf("no CI type named %s", strings.Join(missing, ", "))}
	}
	return nil
}

// Enrol issues an ingest token for host from an enrolment token: named
// "<source>:<host>", bound to the enrolment token's source and types and to
// the scope {"host": host}. A host with an active token is refused
// (ErrConflict), so an enrolment secret can't take over an enrolled host;
// revoke the old token to enrol it again.
func (s *Store) Enrol(ctx context.Context, a Actor, enrolment Token, host string) (string, Token, error) {
	if !enrolment.HasScope(ScopeEnrol) || enrolment.Grant == nil {
		return "", Token{}, errors.New("not an enrolment token")
	}
	if !HostPattern.MatchString(host) {
		return "", Token{}, schema.Problems{fmt.Sprintf("host %q must match %s", host, HostPattern)}
	}
	spec := TokenSpec{
		Name:   enrolment.Grant.Source + ":" + host,
		Scopes: []string{ScopeIngest},
		Grant: &Grant{
			Source: enrolment.Grant.Source,
			Scope:  map[string]string{EnrolScopeKey: host},
			Types:  enrolment.Grant.Types,
		},
	}
	plain, err := s.IssueToken(ctx, a, spec)
	if errors.Is(err, ErrConflict) {
		return "", Token{}, conflictf("host %q is already enrolled: revoke token %q to enrol it again", host, spec.Name)
	}
	if err != nil {
		return "", Token{}, err
	}
	tok, err := s.LookupToken(ctx, plain)
	return plain, tok, err
}

// EnsureBootstrapToken stores plain as an "admin" token if no token exists
// yet, with the admin scope, so a fresh deployment is reachable and its
// tokens can be managed. It reports whether it did.
func (s *Store) EnsureBootstrapToken(ctx context.Context, plain string) (bool, error) {
	var n int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM api_token`).Scan(&n); err != nil {
		return false, err
	}
	if n > 0 {
		return false, nil
	}
	_, err := s.CreateToken(ctx, Actor{Name: "system", Source: "bootstrap"}, "admin", plain, []string{ScopeAdmin})
	return err == nil, err
}

// tokenColumns are scanned by scanToken, in this order.
const tokenColumns = `id, name, scopes, created_at, expires_at, last_used_at, revoked_at, ingest_source, ingest_scope, ingest_types, ingest_more_sources`

func scanToken(row pgx.Row) (TokenInfo, error) {
	var t TokenInfo
	var source *string
	var scope []byte
	var types, more []string
	if err := row.Scan(&t.ID, &t.Name, &t.Scopes, &t.CreatedAt, &t.ExpiresAt, &t.LastUsedAt, &t.RevokedAt, &source, &scope, &types, &more); err != nil {
		return t, err
	}
	if source != nil {
		t.Grant = &Grant{Source: *source, MoreSources: more, Types: types}
		if scope != nil {
			if err := json.Unmarshal(scope, &t.Grant.Scope); err != nil {
				return t, fmt.Errorf("token %s: ingest scope: %w", t.ID, err)
			}
		}
	}
	return t, nil
}

// ErrBadToken is returned for unknown, revoked or expired tokens.
var ErrBadToken = errors.New("invalid token")

// LookupToken authenticates a bearer token.
func (s *Store) LookupToken(ctx context.Context, plain string) (Token, error) {
	if !strings.HasPrefix(plain, TokenPrefix) && len(plain) < 20 {
		return Token{}, ErrBadToken
	}
	t, err := scanToken(s.db.QueryRow(ctx,
		`SELECT `+tokenColumns+` FROM api_token
		  WHERE token_hash = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())`,
		hashToken(plain)))
	if errors.Is(err, pgx.ErrNoRows) {
		return Token{}, ErrBadToken
	}
	if err != nil {
		return Token{}, err
	}
	// Record use at most once a minute, so the read path isn't a write path.
	if t.LastUsedAt == nil || time.Since(*t.LastUsedAt) > time.Minute {
		if _, err := s.db.Exec(ctx, `UPDATE api_token SET last_used_at = now() WHERE id = $1`, t.ID); err != nil {
			return Token{}, err
		}
	}
	return t.Token, nil
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// TokenInfo is a token's metadata as listed by ListTokens.
type TokenInfo struct {
	Token
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

// Active reports whether the token can still authenticate at now.
func (t TokenInfo) Active(now time.Time) bool {
	return t.RevokedAt == nil && (t.ExpiresAt == nil || t.ExpiresAt.After(now))
}

// GetToken returns a token by ID, revoked or not, or ErrNotFound.
func (s *Store) GetToken(ctx context.Context, id string) (TokenInfo, error) {
	t, err := scanToken(s.db.QueryRow(ctx, `SELECT `+tokenColumns+` FROM api_token WHERE id::text = $1`, strings.ToLower(id)))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// ListTokens returns tokens ordered by name, then creation time. Revoked
// tokens are included only if includeRevoked is set.
func (s *Store) ListTokens(ctx context.Context, includeRevoked bool) ([]TokenInfo, error) {
	rows, err := s.db.Query(ctx,
		`SELECT `+tokenColumns+` FROM api_token
		  WHERE $1 OR revoked_at IS NULL
		  ORDER BY name, created_at, id`, includeRevoked)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TokenInfo{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeToken revokes the token whose ID (if ref is a UUID) or name is ref;
// only tokens that are not revoked yet match. The token stops authenticating at once.
// It returns the revoked token, or ErrNotFound.
func (s *Store) RevokeToken(ctx context.Context, a Actor, ref string) (TokenInfo, error) {
	return s.revokeToken(ctx, a, ref, false)
}

// RevokeTokenKeepAdmin is RevokeToken for the API: it refuses (ErrConflict)
// to revoke the last active admin token, so tokens can still be managed.
func (s *Store) RevokeTokenKeepAdmin(ctx context.Context, a Actor, ref string) (TokenInfo, error) {
	return s.revokeToken(ctx, a, ref, true)
}

// lockAdmins locks the active admin tokens (in id order, so two revocations
// can't deadlock) and returns their IDs. Two admins revoking each other at
// once then can't leave none: the second waits, and no longer sees the
// first.
func (s *Store) lockAdmins(ctx context.Context) ([]string, error) {
	rows, err := s.db.Query(ctx,
		`SELECT id::text FROM api_token
		  WHERE 'admin' = ANY (scopes) AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())
		  ORDER BY id FOR NO KEY UPDATE`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) revokeToken(ctx context.Context, a Actor, ref string, keepAdmin bool) (TokenInfo, error) {
	var t TokenInfo
	col := "name"
	if uuidPattern.MatchString(ref) {
		col, ref = "id::text", strings.ToLower(ref)
	}
	err := s.InTx(ctx, func(tx *Store) error {
		var admins []string
		var err error
		if keepAdmin {
			if admins, err = tx.lockAdmins(ctx); err != nil {
				return err
			}
		}
		t, err = scanToken(tx.db.QueryRow(ctx,
			`UPDATE api_token SET revoked_at = now()
			  WHERE revoked_at IS NULL AND `+col+` = $1
			  RETURNING `+tokenColumns, ref))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if keepAdmin && len(admins) == 1 && admins[0] == t.ID {
			return conflictf("%q is the last active admin token: create another first", t.Name)
		}
		return tx.logChange(ctx, a, EntityAPIToken, t.ID, OpUpdate, nil, []FieldDiff{
			{Field: "revoked_at", New: jsonValue(t.RevokedAt)},
		})
	})
	return t, err
}
