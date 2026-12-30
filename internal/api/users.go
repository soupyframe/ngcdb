// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// userRoutes manages the people who have signed in: who they are, whether
// they still may, and their open sessions. All of it needs the admin scope.
// People are never made here: the first sign-in does that, and the provider
// decides their role.
func (s *Server) userRoutes() {
	m := s.mux
	m.Handle("GET /api/users", s.authorize(allowAdmin, s.listUsers))
	m.Handle("GET /api/users/{id}", s.authorize(allowAdmin, s.getUser))
	m.Handle("PATCH /api/users/{id}", s.authorize(allowAdmin, s.patchUser))
	m.Handle("DELETE /api/users/{id}/sessions", s.authorize(allowAdmin, s.endSessions))
	m.Handle("GET /api/users/{id}/history", s.authorize(allowAdmin, s.entityHistory(store.EntityAppUser)))
}

// User is a person in the API: Role is what their open session lets them do
// (the strongest, if they have several), absent without one, as a role is
// read from the provider at each sign-in.
type User struct {
	store.UserInfo
	Role string `json:"role,omitempty"`
}

func userOf(u store.UserInfo) User { return User{UserInfo: u, Role: roleOfScopes(u.SessionScopes)} }

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.UserInfos(r.Context(), "")
	if err != nil {
		s.fail(w, err)
		return
	}
	out := make([]User, len(list))
	for i, u := range list {
		out[i] = userOf(u)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request) {
	if id, ok := pathID(w, r); ok {
		s.writeUser(w, r, id)
	}
}

func (s *Server) writeUser(w http.ResponseWriter, r *http.Request, id string) {
	u, err := s.store.GetUser(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, userOf(u))
}

// UserPatch is the body of PATCH /api/users/{id}.
type UserPatch struct {
	Disabled *bool  `json:"disabled"`
	Source   string `json:"source,omitempty"` // of the change (default api)
}

// patchUser disables or re-enables a person. Disabling ends their sessions
// and refuses their next sign-in, whatever the provider says. Nobody can
// disable themselves, so there is always an administrator left to undo it.
func (s *Server) patchUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req UserPatch
	if !decode(w, r, &req) {
		return
	}
	a, err := actor(r, req.Source)
	if err != nil {
		s.fail(w, err)
		return
	}
	if req.Disabled == nil {
		s.fail(w, schema.Problems{"disabled: required"})
		return
	}
	if sess, ok := r.Context().Value(userKey{}).(store.Session); ok && *req.Disabled && sess.User.ID == id {
		writeError(w, http.StatusConflict, "you can't disable yourself: ask another administrator", nil)
		return
	}
	if _, err := s.store.SetUserDisabled(r.Context(), a, id, *req.Disabled); err != nil {
		s.fail(w, err)
		return
	}
	s.writeUser(w, r, id)
}

// endSessions signs a person out everywhere. They may sign in again, with
// the role the provider gives them then.
func (s *Server) endSessions(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a, err := actor(r, r.URL.Query().Get("source"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.store.GetUser(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	n, err := s.store.RevokeUserSessions(r.Context(), a, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"ended": n})
}
