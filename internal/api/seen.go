// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// seenRoutes registers the network sweep: a scanner reports
// the addresses responding in a prefix flagged for scanning; people list
// the sightings and delete one so its address can be handed out again.
func (s *Server) seenRoutes() {
	m := s.mux
	m.Handle("GET /api/scan-jobs", s.authorize(allowScanJobs, s.scanJobs))
	m.Handle("POST /api/seen-addresses/{source}", s.authorize(allowScan, s.reportScan))
	m.Handle("GET /api/seen-addresses", s.auth(s.listSeenAddresses))
	m.Handle("GET /api/seen-addresses/{id}", s.auth(get(s, s.store.GetSeenAddress)))
	m.Handle("DELETE /api/seen-addresses/{id}", s.auth(remove(s, s.store.DeleteSeenAddress)))
	m.Handle("GET /api/unknown-addresses", s.auth(s.unknownAddresses))
	m.Handle("GET /api/unseen-records", s.auth(s.unseenRecords))
}

// allowScan lets write tokens report for any source, and a scan token or a
// host's ingest token (its ngcdb-agent) for its own; the store checks the
// prefix is theirs.
func allowScan(tok store.Token, r *http.Request) string {
	if (tok.HasScope(store.ScopeScan) || tok.HasScope(store.ScopeIngest)) && tok.Grant != nil {
		if src := r.PathValue("source"); src != tok.Grant.Source {
			return fmt.Sprintf("token may only report for source %q, not %q", tok.Grant.Source, src)
		}
		return ""
	}
	return allowReadWrite(tok, r)
}

// allowReadOrScan takes read tokens and scan tokens (GET only), so a
// scanner can find the prefixes flagged for it.
func allowReadOrScan(tok store.Token, r *http.Request) string {
	if tok.HasScope(store.ScopeScan) && tok.Grant != nil && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return ""
	}
	return allowReadWrite(tok, r)
}

// allowScanJobs takes scan and ingest tokens (a host's agent asks what to
// scan) and read tokens.
func allowScanJobs(tok store.Token, r *http.Request) string {
	if (tok.HasScope(store.ScopeScan) || tok.HasScope(store.ScopeIngest)) && tok.Grant != nil {
		return ""
	}
	return allowReadWrite(tok, r)
}

// scannerOf is who a narrow token scans as; nil for other tokens (any
// flagged prefix).
func scannerOf(r *http.Request) *store.Scanner {
	tok, _ := r.Context().Value(ctxKey{}).(store.Token)
	switch {
	case tok.Grant == nil:
		return nil
	case tok.HasScope(store.ScopeScan):
		return &store.Scanner{Source: tok.Grant.Source}
	case tok.HasScope(store.ScopeIngest):
		key, _ := json.Marshal(tok.Grant.Scope) // as reconcile keys ingest_presence
		return &store.Scanner{Source: tok.Grant.Source, ScopeKey: string(key)}
	}
	return nil
}

// scanJobs is GET /api/scan-jobs: the prefixes the asking scanner is to
// scan (for a host's agent, those whose scanning host it reports); every
// flagged prefix for a read token.
func (s *Server) scanJobs(w http.ResponseWriter, r *http.Request) {
	var out []store.Prefix
	var err error
	if sc := scannerOf(r); sc != nil {
		out, err = s.store.ScanJobs(r.Context(), *sc)
	} else {
		scan := true
		out, err = s.store.ListPrefixes(r.Context(), store.PrefixFilter{Scan: &scan})
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// scanReport is the body of POST /api/seen-addresses/{source}: the
// addresses responding in one prefix, each with how it was seen.
type scanReport struct {
	Prefix    string           `json:"prefix"`
	Addresses []store.Sighting `json:"addresses"`
}

func (s *Server) reportScan(w http.ResponseWriter, r *http.Request) {
	var b scanReport
	if !decode(w, r, &b) {
		return
	}
	if b.Prefix == "" {
		s.fail(w, schema.Problems{"prefix: required"})
		return
	}
	res, err := s.store.ReportScan(r.Context(), scannerOf(r), r.PathValue("source"), b.Prefix, b.Addresses)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) listSeenAddresses(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for k := range q {
		if k != "within" && k != "address" && k != "source" {
			s.fail(w, schema.Problems{fmt.Sprintf("unknown parameter %q (want within, address, source)", k)})
			return
		}
	}
	out, err := s.store.ListSeenAddresses(r.Context(), store.SeenFilter{
		Within: q.Get("within"), Address: q.Get("address"), Source: q.Get("source"),
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// unknownAddresses lists the addresses seen responding with no address
// record and no CI: what the sweep found that ngcdb can't account for.
func (s *Server) unknownAddresses(w http.ResponseWriter, r *http.Request) {
	for k := range r.URL.Query() {
		s.fail(w, schema.Problems{fmt.Sprintf("unknown parameter %q (none taken)", k)})
		return
	}
	out, err := s.store.UnknownAddresses(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// unseenRecords lists address records in swept prefixes that nothing has
// answered from for ?days= (default 30): likely stale reservations.
// ?kept=true lists the ones a person kept (dismissal queue "unseen").
func (s *Server) unseenRecords(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	days, kept := 30, false
	for k, v := range q {
		var err error
		switch k {
		case "days":
			days, err = strconv.Atoi(v[0])
		case "kept":
			kept, err = strconv.ParseBool(v[0])
		default:
			s.fail(w, schema.Problems{fmt.Sprintf("unknown parameter %q (want days, kept)", k)})
			return
		}
		if err != nil {
			s.fail(w, schema.Problems{fmt.Sprintf("%s %q is not valid", k, v[0])})
			return
		}
	}
	out, err := s.store.UnseenRecords(r.Context(), days, kept)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// scanParam reads ?scan=true|false for GET /api/prefixes; absent is nil.
func scanParam(r *http.Request) (*bool, error) {
	v, ok := r.URL.Query()["scan"]
	if !ok {
		return nil, nil
	}
	b, err := strconv.ParseBool(v[0])
	if err != nil {
		return nil, schema.Problems{fmt.Sprintf("scan %q must be true or false", v[0])}
	}
	return &b, nil
}
