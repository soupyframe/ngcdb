// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Entities for people who sign in through OpenID Connect.
const (
	EntityAppUser = "app_user"
	EntitySession = "session"
)

// UserActorPrefix and TokenActorPrefix start the change_log actor of a person
// and of an API token. A user's handle is limited to [A-Za-z0-9._@+-], so no
// handle or token name can make one actor read as another: "user:" and
// "token:" are never part of the other's name part by accident, and a token
// called "user:bob" is the actor "token:user:bob".
const (
	UserActorPrefix  = "user:"
	TokenActorPrefix = "token:"
)

// SessionPrefix starts every session secret.
const SessionPrefix = "ngcdb_s_"

// AppUser is a person who has signed in.
type AppUser struct {
	ID           string     `json:"id"`
	Issuer       string     `json:"issuer"`
	Subject      string     `json:"subject"`
	TenantID     string     `json:"tenant_id,omitempty"`
	ObjectID     string     `json:"object_id,omitempty"`
	Handle       string     `json:"handle"` // the name in change_log: user:<handle>
	DisplayName  string     `json:"display_name"`
	Email        string     `json:"email"`
	Disabled     bool       `json:"disabled"`
	LastSignInAt *time.Time `json:"last_sign_in_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}

// UserClaims is what a sign-in tells us about a person.
type UserClaims struct {
	Issuer, Subject    string
	TenantID, ObjectID string // Entra only; Subject is then the object ID
	Preferred          string // preferred_username, the base of the handle
	DisplayName, Email string
}

const userColumns = `id, issuer, subject, coalesce(tenant_id, ''), coalesce(object_id, ''), handle,
	display_name, email, disabled, last_sign_in_at, created_at`

func scanUser(row pgx.Row) (AppUser, error) {
	var u AppUser
	err := row.Scan(&u.ID, &u.Issuer, &u.Subject, &u.TenantID, &u.ObjectID, &u.Handle,
		&u.DisplayName, &u.Email, &u.Disabled, &u.LastSignInAt, &u.CreatedAt)
	return u, err
}

var handleUnsafe = regexp.MustCompile(`[^A-Za-z0-9._@+-]+`)

// handleBase turns a name or email into a handle: unsafe characters become
// "-", at most 56 characters (room for a numeric suffix).
func handleBase(claims UserClaims) string {
	for _, c := range []string{claims.Preferred, claims.Email, claims.DisplayName} {
		h := strings.Trim(handleUnsafe.ReplaceAllString(strings.TrimSpace(c), "-"), "-.")
		if len(h) > 56 {
			h = h[:56]
		}
		if h != "" {
			return h
		}
	}
	return "user"
}

// UpsertUser records a sign-in. A person is found by (issuer, subject); a new
// one gets a unique handle. A changed display name or email is logged (as
// user:<handle>, source oidc); the last sign-in time, like a token's last use,
// is not a logged change, and a sign-in that changes nothing writes no entry.
// A disabled user is returned as is, with no sign-in recorded.
func (s *Store) UpsertUser(ctx context.Context, c UserClaims) (AppUser, error) {
	if c.Issuer == "" || c.Subject == "" {
		return AppUser{}, errors.New("store: user needs an issuer and a subject")
	}
	var u AppUser
	err := s.InTx(ctx, func(tx *Store) error {
		var err error
		u, err = scanUser(tx.db.QueryRow(ctx,
			`SELECT `+userColumns+` FROM app_user WHERE issuer = $1 AND subject = $2 FOR UPDATE`, c.Issuer, c.Subject))
		if err == nil {
			return tx.updateUser(ctx, &u, c)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return tx.createUser(ctx, &u, c)
	})
	return u, err
}

func (s *Store) updateUser(ctx context.Context, u *AppUser, c UserClaims) error {
	if u.Disabled {
		return nil
	}
	var diff []FieldDiff
	diff = diffField(diff, "display_name", u.DisplayName, c.DisplayName)
	diff = diffField(diff, "email", u.Email, c.Email)
	if _, err := s.db.Exec(ctx,
		`UPDATE app_user SET display_name = $2, email = $3, last_sign_in_at = now() WHERE id = $1`,
		u.ID, c.DisplayName, c.Email); err != nil {
		return err
	}
	u.DisplayName, u.Email = c.DisplayName, c.Email
	now := time.Now()
	u.LastSignInAt = &now
	return s.logChange(ctx, Actor{Name: UserActorPrefix + u.Handle, Source: "oidc"}, EntityAppUser, u.ID, OpUpdate, nil, diff)
}

func (s *Store) createUser(ctx context.Context, u *AppUser, c UserClaims) error {
	base := handleBase(c)
	for n := 0; n < 50; n++ {
		handle := base
		if n > 0 {
			handle = fmt.Sprintf("%s-%d", base, n+1)
		}
		row := s.db.QueryRow(ctx,
			`INSERT INTO app_user (issuer, subject, tenant_id, object_id, handle, display_name, email, last_sign_in_at)
			 VALUES ($1, $2, nullif($3, ''), nullif($4, ''), $5, $6, $7, now())
			 ON CONFLICT DO NOTHING RETURNING `+userColumns,
			c.Issuer, c.Subject, c.TenantID, c.ObjectID, handle, c.DisplayName, c.Email)
		var err error
		*u, err = scanUser(row)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // the handle is taken (or the person was just added by another sign-in)
		}
		if err != nil {
			return err
		}
		return s.logChange(ctx, Actor{Name: UserActorPrefix + u.Handle, Source: "oidc"}, EntityAppUser, u.ID, OpCreate, nil, []FieldDiff{
			{Field: "issuer", New: jsonValue(u.Issuer)},
			{Field: "subject", New: jsonValue(u.Subject)},
			{Field: "tenant_id", New: jsonValue(u.TenantID)},
			{Field: "handle", New: jsonValue(u.Handle)},
			{Field: "display_name", New: jsonValue(u.DisplayName)},
			{Field: "email", New: jsonValue(u.Email)},
		})
	}
	// A concurrent sign-in of the same person made them between our SELECT and INSERT.
	var err error
	*u, err = scanUser(s.db.QueryRow(ctx, `SELECT `+userColumns+` FROM app_user WHERE issuer = $1 AND subject = $2`, c.Issuer, c.Subject))
	if err != nil {
		return fmt.Errorf("store: no free handle for %q", base)
	}
	return nil
}

// UserInfo is a person as an administrator sees them: with the sessions
// they have open.
type UserInfo struct {
	AppUser
	Sessions      int        `json:"sessions"`                  // live ones
	SessionScopes []string   `json:"session_scopes,omitempty"`  // of the one that may do most
	SessionsEnd   *time.Time `json:"sessions_end_at,omitempty"` // when the last one expires
}

// UserInfos returns everyone who has signed in with their live sessions, by
// handle; with a ref, only the person with that ID or handle (ignoring
// case, as handles are unique that way).
func (s *Store) UserInfos(ctx context.Context, ref string) ([]UserInfo, error) {
	rows, err := s.db.Query(ctx,
		`WITH live AS (
			SELECT user_id, count(*) AS n, max(expires_at) AS ends,
			       (array_agg(array_to_string(scopes, ',') ORDER BY cardinality(scopes) DESC))[1] AS scopes
			  FROM session WHERE revoked_at IS NULL AND expires_at > now() GROUP BY user_id)
		 SELECT `+userColumns+`, coalesce(n, 0), coalesce(scopes, ''), ends
		   FROM app_user LEFT JOIN live ON user_id = id
		  WHERE $1 = '' OR id::text = lower($1) OR lower(handle) = lower($1)
		  ORDER BY lower(handle)`, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserInfo{}
	for rows.Next() {
		var u UserInfo
		var scopes string
		if err := rows.Scan(&u.ID, &u.Issuer, &u.Subject, &u.TenantID, &u.ObjectID, &u.Handle,
			&u.DisplayName, &u.Email, &u.Disabled, &u.LastSignInAt, &u.CreatedAt,
			&u.Sessions, &scopes, &u.SessionsEnd); err != nil {
			return nil, err
		}
		if scopes != "" {
			u.SessionScopes = strings.Split(scopes, ",")
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// GetUser returns the person with this ID or handle.
func (s *Store) GetUser(ctx context.Context, ref string) (UserInfo, error) {
	if ref == "" {
		return UserInfo{}, ErrNotFound
	}
	list, err := s.UserInfos(ctx, ref)
	if err != nil {
		return UserInfo{}, err
	}
	if len(list) == 0 {
		return UserInfo{}, ErrNotFound
	}
	return list[0], nil
}

// ListUsers returns everyone who has signed in, by handle.
func (s *Store) ListUsers(ctx context.Context) ([]AppUser, error) {
	rows, err := s.db.Query(ctx, `SELECT `+userColumns+` FROM app_user ORDER BY lower(handle)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AppUser{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// SetUserDisabled disables or re-enables a person. Either way their sessions
// end at once: re-enabling must not bring back one that a sign-in racing
// with the disabling left behind. Both are logged; setting what is already
// set is not.
func (s *Store) SetUserDisabled(ctx context.Context, a Actor, id string, disabled bool) (AppUser, error) {
	var u AppUser
	err := s.InTx(ctx, func(tx *Store) error {
		var err error
		u, err = scanUser(tx.db.QueryRow(ctx, `SELECT `+userColumns+` FROM app_user WHERE id::text = $1 FOR UPDATE`, strings.ToLower(id)))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if u.Disabled == disabled {
			return nil
		}
		if _, err := tx.db.Exec(ctx, `UPDATE app_user SET disabled = $2 WHERE id = $1`, u.ID, disabled); err != nil {
			return err
		}
		u.Disabled = disabled
		if err := tx.logChange(ctx, a, EntityAppUser, u.ID, OpUpdate, nil, []FieldDiff{
			{Field: "disabled", Old: jsonValue(!disabled), New: jsonValue(disabled)}}); err != nil {
			return err
		}
		_, err = tx.revokeSessions(ctx, a, "user_id = $1", u.ID)
		return err
	})
	return u, err
}

// Session is a signed-in browser session as the API sees it.
type Session struct {
	ID        string
	Scopes    []string
	CreatedAt time.Time
	ExpiresAt time.Time
	User      AppUser
}

// ErrBadSession is returned for an unknown, expired or revoked session, or one
// of a disabled user.
var ErrBadSession = errors.New("invalid session")

func hashSession(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// CreateSession starts a session for a person with the given scopes (read;
// read and write; or read, write and admin), lasting ttl. It returns the
// secret for the cookie, which is stored only as a hash. Sessions are not
// change_log entries when made (like a token's use), but their revocation is.
func (s *Store) CreateSession(ctx context.Context, userID string, scopes []string, ttl time.Duration) (string, Session, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", Session{}, err
	}
	secret := SessionPrefix + base64.RawURLEncoding.EncodeToString(b)
	var sess Session
	err := s.db.QueryRow(ctx,
		`INSERT INTO session (token_hash, user_id, scopes, expires_at)
		 VALUES ($1, $2, $3, now() + $4 * interval '1 second') RETURNING id, created_at, expires_at`,
		hashSession(secret), userID, scopes, ttl.Seconds()).Scan(&sess.ID, &sess.CreatedAt, &sess.ExpiresAt)
	if err != nil {
		return "", Session{}, mapPgError(err)
	}
	sess.Scopes = scopes
	return secret, sess, nil
}

// LookupSession authenticates a session cookie's secret.
func (s *Store) LookupSession(ctx context.Context, secret string) (Session, error) {
	if !strings.HasPrefix(secret, SessionPrefix) {
		return Session{}, ErrBadSession
	}
	var sess Session
	row := s.db.QueryRow(ctx,
		`SELECT s.id, s.scopes, s.created_at, s.expires_at,
		        u.id, u.issuer, u.subject, coalesce(u.tenant_id, ''), coalesce(u.object_id, ''), u.handle,
		        u.display_name, u.email, u.disabled, u.last_sign_in_at, u.created_at
		   FROM session s JOIN app_user u ON u.id = s.user_id
		  WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > now() AND NOT u.disabled`,
		hashSession(secret))
	u := &sess.User
	err := row.Scan(&sess.ID, &sess.Scopes, &sess.CreatedAt, &sess.ExpiresAt,
		&u.ID, &u.Issuer, &u.Subject, &u.TenantID, &u.ObjectID, &u.Handle,
		&u.DisplayName, &u.Email, &u.Disabled, &u.LastSignInAt, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrBadSession
	}
	return sess, err
}

// RevokeSession ends the session with this secret, logged as a. It reports
// whether a live session was found.
func (s *Store) RevokeSession(ctx context.Context, a Actor, secret string) (bool, error) {
	var n int
	err := s.InTx(ctx, func(tx *Store) error {
		var err error
		n, err = tx.revokeSessions(ctx, a, "token_hash = $1", hashSession(secret))
		return err
	})
	return n > 0, err
}

// RevokeUserSessions ends every live session of a person, logged as a, and
// returns how many.
func (s *Store) RevokeUserSessions(ctx context.Context, a Actor, userID string) (int, error) {
	var n int
	err := s.InTx(ctx, func(tx *Store) error {
		var err error
		n, err = tx.revokeSessions(ctx, a, "user_id = $1", userID)
		return err
	})
	return n, err
}

// revokeSessions revokes the live sessions matching where (one argument) and
// logs each. It must run inside a transaction.
func (s *Store) revokeSessions(ctx context.Context, a Actor, where string, arg any) (int, error) {
	rows, err := s.db.Query(ctx,
		`UPDATE session SET revoked_at = now()
		  WHERE revoked_at IS NULL AND expires_at > now() AND `+where+` RETURNING id::text, revoked_at`, arg)
	if err != nil {
		return 0, err
	}
	type rev struct {
		id string
		at time.Time
	}
	revs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (rev, error) {
		var v rev
		return v, r.Scan(&v.id, &v.at)
	})
	if err != nil {
		return 0, err
	}
	for _, v := range revs {
		if err := s.logChange(ctx, a, EntitySession, v.id, OpUpdate, nil, []FieldDiff{{Field: "revoked_at", New: jsonValue(v.at)}}); err != nil {
			return 0, err
		}
	}
	return len(revs), nil
}

// PurgeSessions deletes sessions that ended (expired or revoked) more than
// grace ago. Their revocations stay in change_log.
func (s *Store) PurgeSessions(ctx context.Context, grace time.Duration) (int64, error) {
	tag, err := s.db.Exec(ctx,
		`DELETE FROM session
		  WHERE least(expires_at, coalesce(revoked_at, expires_at)) < now() - $1 * interval '1 second'`, grace.Seconds())
	return tag.RowsAffected(), err
}
