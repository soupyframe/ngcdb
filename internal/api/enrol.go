// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"

	"github.com/soupyframe/ngcdb/internal/store"
)

// EnrolRequest is the body of POST /api/enrol.
type EnrolRequest struct {
	// Host is the agent's ID (usually its FQDN); the new token is bound to
	// the ingest scope {"host": Host}.
	Host string `json:"host"`
}

// EnrolResponse is the reply to POST /api/enrol. Token is the secret,
// shown this once.
type EnrolResponse struct {
	Name  string      `json:"name"`
	Token string      `json:"token"`
	Grant store.Grant `json:"grant"`
}

// postEnrol issues a host's ingest token from an enrolment token:
// 201 with the secret, 409 if the host already has one.
func (s *Server) postEnrol(w http.ResponseWriter, r *http.Request) {
	var req EnrolRequest
	if !decode(w, r, &req) {
		return
	}
	a, err := actor(r, "enrol")
	if err != nil {
		s.fail(w, err)
		return
	}
	enrolment, _ := r.Context().Value(ctxKey{}).(store.Token)
	plain, tok, err := s.store.Enrol(r.Context(), a, enrolment, req.Host)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, EnrolResponse{Name: tok.Name, Token: plain, Grant: *tok.Grant})
}
